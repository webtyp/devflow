package devflow_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"webtyp.com/command"
	"webtyp.com/devflow"
	gitmod "webtyp.com/git"
)

func TestWorkspaceWave_PublishesAllUnpublishedReposInOneWave(t *testing.T) {
	root := t.TempDir()
	// Two independent unpublished sibling libs + app depending on both + clean external dependent
	libA, libARemote := initChainRepo(t, root, "liba", "github.com/test/liba", "", "v0.1.0")
	libB, libBRemote := initChainRepo(t, root, "libb", "github.com/test/libb", "", "v0.2.0")
	app, appRemote := initChainRepo(t, root, "app", "github.com/test/app",
		"module github.com/test/app\n\ngo 1.20\n\nrequire (\n\tgithub.com/test/liba v0.1.0\n\tgithub.com/test/libb v0.2.0\n)\n\nreplace (\n\tgithub.com/test/liba => ../liba\n\tgithub.com/test/libb => ../libb\n)\n", "v0.3.0")
	// Clean external dependent requiring both liba and libb (no uncommitted work)
	initChainRepo(t, root, "consumer", "github.com/test/consumer",
		"module github.com/test/consumer\n\ngo 1.20\n\nrequire (\n\tgithub.com/test/liba v0.1.0\n\tgithub.com/test/libb v0.2.0\n)\n", "v0.4.0")

	_ = os.WriteFile(filepath.Join(libA, "edit.go"), []byte("package liba\n"), 0o644)
	_ = os.WriteFile(filepath.Join(libB, "edit.go"), []byte("package libb\n"), 0o644)
	_ = os.WriteFile(filepath.Join(app, "edit.go"), []byte("package app\n"), 0o644)

	goCommandsMocked(t)
	defer testChdir(t, app)()
	g, _ := newRealGoForDir(t, app)
	g.SetWorkspaceWave(true)

	var mu sync.Mutex
	calls := map[string][]gitmod.DepBump{}
	g.SetCascadeProcessFn(func(node devflow.CascadeNode, bumps []gitmod.DepBump, rootCause string) (devflow.CascadeOutcome, error) {
		mu.Lock()
		calls[node.ModulePath] = append(calls[node.ModulePath], bumps...)
		mu.Unlock()
		return devflow.CascadeOutcome{Status: devflow.CascadeStatusPublished, Version: "v0.4.1"}, nil
	})
	defer g.SetCascadeProcessFn(nil)

	if _, err := g.Push("feat: workspace wave", "", true, true, false, true, false, false, root); err != nil {
		t.Fatalf("Push failed: %v", err)
	}

	if !strings.Contains(remoteTags(t, libARemote), "v0.1.1") {
		t.Errorf("liba must publish v0.1.1; got %s", remoteTags(t, libARemote))
	}
	if !strings.Contains(remoteTags(t, libBRemote), "v0.2.1") {
		t.Errorf("libb must publish v0.2.1; got %s", remoteTags(t, libBRemote))
	}
	if !strings.Contains(remoteTags(t, appRemote), "v0.3.1") {
		t.Errorf("app must publish v0.3.1; got %s", remoteTags(t, appRemote))
	}
	if got := len(calls["github.com/test/consumer"]); got != 2 {
		t.Errorf("consumer must receive both bumps in a single consolidated cascade pass; got %v", calls["github.com/test/consumer"])
	}
	if len(calls["github.com/test/liba"]) != 0 || len(calls["github.com/test/libb"]) != 0 || len(calls["github.com/test/app"]) != 0 {
		t.Errorf("wave repos must not be re-processed by cascade; calls=%v", calls)
	}
}

func TestWaitForVersionAvailable_UsesDirectProxyAndCachesPerWave(t *testing.T) {
	orig := command.Exec
	t.Cleanup(func() { command.Exec = orig })

	var calls int32
	command.Exec = func(name string, args ...string) *exec.Cmd {
		if name == "go" && len(args) >= 2 && args[0] == "list" && args[1] == "-m" {
			atomic.AddInt32(&calls, 1)
			// Use sh to inspect GOPROXY in the command's actual Env when Run executes
			return exec.Command("sh", "-c", `case "$GOPROXY" in *direct*) exit 0 ;; *) exit 1 ;; esac`)
		}
		return orig(name, args...)
	}

	g := newGoHandlerWithMockBackup(t, &MockGitClient{})
	g.SetRetryConfig(time.Millisecond, 2)

	if err := g.WaitForVersionAvailable("github.com/test/mod", "v1.2.3"); err != nil {
		t.Fatalf("expected GOPROXY=direct to be set; err=%v", err)
	}
	if err := g.WaitForVersionAvailable("github.com/test/mod", "v1.2.3"); err != nil {
		t.Fatalf("second cached call failed: %v", err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("expected WaitForVersionAvailable to cache verified version and call go list once; got %d", got)
	}
}

func TestWorkspaceWave_FailureCutsOnlyAffectedBranch(t *testing.T) {
	root := t.TempDir()
	good, goodRemote := initChainRepo(t, root, "good", "github.com/test/good", "", "v0.1.0")
	bad, badRemote := initChainRepo(t, root, "bad", "github.com/test/bad", "", "v0.2.0")
	depBad, depBadRemote := initChainRepo(t, root, "depbad", "github.com/test/depbad",
		"module github.com/test/depbad\n\ngo 1.20\n\nrequire github.com/test/bad v0.2.0\n\nreplace github.com/test/bad => ../bad\n", "v0.3.0")

	_ = os.WriteFile(filepath.Join(good, "edit.go"), []byte("package good\n"), 0o644)
	_ = os.WriteFile(filepath.Join(bad, "edit.go"), []byte("package bad\n"), 0o644)
	_ = os.WriteFile(filepath.Join(depBad, "edit.go"), []byte("package depbad\n"), 0o644)

	orig := command.Exec
	t.Cleanup(func() { command.Exec = orig })
	command.Exec = func(name string, args ...string) *exec.Cmd {
		joined := strings.Join(args, " ")
		if name == "go" {
			switch {
			case strings.HasPrefix(joined, "mod edit"):
				return orig(name, args...)
			case joined == "version":
				return exec.Command("echo", "go version go1.20 linux/amd64")
			case strings.HasPrefix(joined, "vet"):
				return exec.Command("sh", "-c", `case "$PWD" in */bad) echo 'bad vet failure' >&2; exit 1;; *) exit 0;; esac`)
			}
			return exec.Command("true")
		}
		return orig(name, args...)
	}

	defer testChdir(t, good)()
	g, _ := newRealGoForDir(t, good)
	g.SetWorkspaceWave(true)
	g.SetCascadeProcessFn(func(node devflow.CascadeNode, bumps []gitmod.DepBump, rootCause string) (devflow.CascadeOutcome, error) {
		return devflow.CascadeOutcome{Status: devflow.CascadeStatusSkipped}, nil
	})
	defer g.SetCascadeProcessFn(nil)

	_, err := g.Push("feat: partial", "", false, true, false, true, false, false, root)
	if err == nil {
		t.Fatal("expected partial failure error, got nil")
	}

	if !strings.Contains(remoteTags(t, goodRemote), "v0.1.1") {
		t.Errorf("good must publish v0.1.1; got %s", remoteTags(t, goodRemote))
	}
	if strings.Contains(remoteTags(t, badRemote), "v0.2.1") {
		t.Errorf("bad must NOT be published after failure")
	}
	if strings.Contains(remoteTags(t, depBadRemote), "v0.3.1") {
		t.Errorf("depBad must NOT be published when upstream bad failed")
	}

	errStr := err.Error()
	if !strings.Contains(errStr, "/tmp/gopush-gate-bad.log") {
		t.Errorf("error must mention log path /tmp/gopush-gate-bad.log; got:\n%s", errStr)
	}
	if !strings.Contains(errStr, "good") || !strings.Contains(errStr, "bad") || !strings.Contains(errStr, "depbad") {
		t.Errorf("error must summarize published (good), failed (bad), and blocked (depbad); got:\n%s", errStr)
	}
}

func TestWorkspaceWave_SkipsActiveCodejobReposInWorkspace(t *testing.T) {
	root := t.TempDir()
	app, appRemote := initChainRepo(t, root, "app", "github.com/test/app", "", "v0.1.0")
	other, otherRemote := initChainRepo(t, root, "other", "github.com/test/other", "", "v0.2.0")

	_ = os.WriteFile(filepath.Join(app, "edit.go"), []byte("package app\n"), 0o644)
	_ = os.WriteFile(filepath.Join(other, "edit.go"), []byte("package other\n"), 0o644)
	if err := os.MkdirAll(filepath.Join(other, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(other, "docs", "PLAN.md"), []byte("---\nPLAN: \"test\"\nSTATUS: running\n---\n# Active plan\n"), 0o644)

	goCommandsMocked(t)
	defer testChdir(t, app)()
	g, lines := newRealGoForDir(t, app)
	g.SetWorkspaceWave(true)
	g.SetCascadeProcessFn(func(node devflow.CascadeNode, bumps []gitmod.DepBump, rootCause string) (devflow.CascadeOutcome, error) {
		return devflow.CascadeOutcome{Status: devflow.CascadeStatusSkipped}, nil
	})
	defer g.SetCascadeProcessFn(nil)

	if _, err := g.Push("feat: skip active", "", true, true, false, true, false, false, root); err != nil {
		t.Fatalf("Push failed: %v", err)
	}

	if !strings.Contains(remoteTags(t, appRemote), "v0.1.1") {
		t.Errorf("app must publish v0.1.1; got %s", remoteTags(t, appRemote))
	}
	if strings.Contains(remoteTags(t, otherRemote), "v0.2.1") {
		t.Errorf("other with active codejob must NOT be published")
	}
	out := strings.Join(*lines, "\n")
	if !strings.Contains(out, "codejob session active") {
		t.Errorf("expected console output to contain 'codejob session active'; got:\n%s", out)
	}
}

func TestWorkspaceWave_NoCascadePublishesOnlyCurrentAndItsReplaces(t *testing.T) {
	root := t.TempDir()
	app, appRemote := initChainRepo(t, root, "app", "github.com/test/app", "", "v0.1.0")
	unrelated, unrelatedRemote := initChainRepo(t, root, "unrelated", "github.com/test/unrelated", "", "v0.2.0")

	_ = os.WriteFile(filepath.Join(app, "edit.go"), []byte("package app\n"), 0o644)
	_ = os.WriteFile(filepath.Join(unrelated, "edit.go"), []byte("package unrelated\n"), 0o644)

	goCommandsMocked(t)
	defer testChdir(t, app)()
	g, _ := newRealGoForDir(t, app)
	g.SetWorkspaceWave(true)

	if _, err := g.Push("feat: only here", "", true, true, true, true, false, false, root); err != nil {
		t.Fatalf("Push failed: %v", err)
	}

	if !strings.Contains(remoteTags(t, appRemote), "v0.1.1") {
		t.Errorf("app must publish v0.1.1; got %s", remoteTags(t, appRemote))
	}
	if strings.Contains(remoteTags(t, unrelatedRemote), "v0.2.1") {
		t.Errorf("unrelated must NOT be published when skipDependents=true")
	}
}

func TestGoPush_DefaultPublishesOnlyCurrentRepoAndItsReplaces(t *testing.T) {
	root := t.TempDir()
	app, appRemote := initChainRepo(t, root, "app", "github.com/test/app", "", "v0.1.0")
	unrelated, unrelatedRemote := initChainRepo(t, root, "unrelated", "github.com/test/unrelated", "", "v0.2.0")
	initChainRepo(t, root, "unrelated_consumer", "github.com/test/unrelated_consumer",
		"module github.com/test/unrelated_consumer\n\ngo 1.20\n\nrequire github.com/test/unrelated v0.2.0\n", "v0.3.0")

	_ = os.WriteFile(filepath.Join(app, "edit.go"), []byte("package app\n"), 0o644)
	_ = os.WriteFile(filepath.Join(unrelated, "edit.go"), []byte("package unrelated\n"), 0o644)

	goCommandsMocked(t)
	defer testChdir(t, app)()
	g, _ := newRealGoForDir(t, app)

	var cascadeCalls []string
	g.SetCascadeProcessFn(func(node devflow.CascadeNode, bumps []gitmod.DepBump, rootCause string) (devflow.CascadeOutcome, error) {
		cascadeCalls = append(cascadeCalls, node.ModulePath)
		return devflow.CascadeOutcome{Status: devflow.CascadeStatusPublished, Version: "v0.3.1"}, nil
	})
	defer g.SetCascadeProcessFn(nil)

	// Default Push (workspaceWave=false, skipDependents=false): must ONLY publish app and never touch unrelated.
	if _, err := g.Push("feat: only app", "", true, true, false, true, false, false, root); err != nil {
		t.Fatalf("Push failed: %v", err)
	}

	if !strings.Contains(remoteTags(t, appRemote), "v0.1.1") {
		t.Errorf("app must publish v0.1.1; got %s", remoteTags(t, appRemote))
	}
	if strings.Contains(remoteTags(t, unrelatedRemote), "v0.2.1") {
		t.Errorf("unrelated repo must NOT be published by default gopush in app")
	}
	if len(cascadeCalls) != 0 {
		t.Errorf("unrelated_consumer must NOT be cascaded when publishing app; got %v", cascadeCalls)
	}
}

func TestCascade_ParallelLevelsRespectOrderAndRaceFree(t *testing.T) {
	tmp := t.TempDir()
	rootDir := testWriteModule(t, tmp, "root")
	for _, name := range []string{"m1", "m2", "m3", "m4"} {
		testWriteModule(t, tmp, name, "root")
	}
	testWriteModule(t, tmp, "final", "m1", "m2", "m3", "m4")

	g := newCascadeHandler(t, rootDir)

	var mu sync.Mutex
	var active int32
	var maxConcurrent int32
	finished := map[string]bool{}
	var finalSawAll bool
	var finalBumps int

	g.SetCascadeProcessFn(func(node devflow.CascadeNode, bumps []gitmod.DepBump, rootCause string) (devflow.CascadeOutcome, error) {
		cur := atomic.AddInt32(&active, 1)
		for {
			prev := atomic.LoadInt32(&maxConcurrent)
			if cur <= prev || atomic.CompareAndSwapInt32(&maxConcurrent, prev, cur) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)

		mu.Lock()
		if node.ModulePath == "github.com/test/final" {
			finalSawAll = finished["github.com/test/m1"] &&
				finished["github.com/test/m2"] &&
				finished["github.com/test/m3"] &&
				finished["github.com/test/m4"]
			finalBumps = len(bumps)
		}
		finished[node.ModulePath] = true
		mu.Unlock()

		atomic.AddInt32(&active, -1)
		return devflow.CascadeOutcome{Status: devflow.CascadeStatusPublished, Version: "v1.0.1"}, nil
	})
	defer g.SetCascadeProcessFn(nil)

	report := g.RunCascade("github.com/test/root", "v1.0.0", "", tmp)

	if !finalSawAll {
		t.Errorf("final must run after m1..m4 finish")
	}
	if finalBumps != 4 {
		t.Errorf("final must receive all 4 bumps; got %d", finalBumps)
	}
	if len(report.Entries) != 5 {
		t.Fatalf("expected 5 entries in report; got %d", len(report.Entries))
	}
	wantOrder := []string{
		"github.com/test/m1",
		"github.com/test/m2",
		"github.com/test/m3",
		"github.com/test/m4",
		"github.com/test/final",
	}
	for i, want := range wantOrder {
		if report.Entries[i].ModulePath != want {
			t.Errorf("entry %d = %s, want deterministic order %s", i, report.Entries[i].ModulePath, want)
		}
	}
	if slots := devflow.GoTestHostSlots(); slots > 1 && atomic.LoadInt32(&maxConcurrent) < 2 {
		t.Errorf("expected parallel execution (maxConcurrent >= 2) with GoTestHostSlots=%d; got %d", slots, maxConcurrent)
	}
}

func TestCascadeGate_UsesFastGotestFlags(t *testing.T) {
	tmp := t.TempDir()
	depDir, _ := initChainRepo(t, tmp, "dep", "github.com/test/dep",
		"module github.com/test/dep\n\ngo 1.20\n\nrequire github.com/test/lib v0.1.0\n", "v0.1.0")

	var mu sync.Mutex
	var gotestArgs []string
	orig := command.Exec
	t.Cleanup(func() { command.Exec = orig })
	command.Exec = func(name string, args ...string) *exec.Cmd {
		joined := strings.Join(args, " ")
		switch name {
		case "go":
			if joined == "version" {
				return exec.Command("echo", "go version go1.20 linux/amd64")
			}
			if joined == "mod tidy" {
				return exec.Command("bash", "-c", "echo '// tidy' >> go.mod")
			}
			return exec.Command("true")
		case "gotest":
			mu.Lock()
			gotestArgs = append([]string(nil), args...)
			mu.Unlock()
			return exec.Command("echo", "tests ok")
		}
		return orig(name, args...)
	}

	g := newGoHandlerWithMockBackup(t, &MockGitClient{})
	g.SetConsoleOutput(func(string) {})
	g.SetRetryConfig(time.Millisecond, 1)

	if _, err := g.UpdateDependentModule(depDir, []gitmod.DepBump{{ModulePath: "github.com/test/lib", NewVersion: "v0.1.1"}}, "feat: x"); err != nil {
		t.Fatalf("UpdateDependentModule failed: %v", err)
	}

	joined := " " + strings.Join(gotestArgs, " ") + " "
	for _, want := range []string{" -t ", " 60 ", " -skip-race ", " -no-badges "} {
		if !strings.Contains(joined, want) {
			t.Errorf("gotest args must contain %q; got %v", strings.TrimSpace(want), gotestArgs)
		}
	}
	if strings.Contains(joined, " -no-cache ") {
		t.Errorf("gotest args must NOT contain -no-cache; got %v", gotestArgs)
	}
}

func TestCascade_DAGSchedulerDoesNotBlockFastBranchOnSlowSibling(t *testing.T) {
	tmp := t.TempDir()
	rootDir := testWriteModule(t, tmp, "root")
	testWriteModule(t, tmp, "slow", "root")
	testWriteModule(t, tmp, "fast", "root")
	testWriteModule(t, tmp, "fastdep", "fast")

	g := newCascadeHandler(t, rootDir)

	var slowDone atomic.Bool
	var fastDepStartedBeforeSlowDone atomic.Bool
	slowRelease := make(chan struct{})

	g.SetCascadeProcessFn(func(node devflow.CascadeNode, bumps []gitmod.DepBump, rootCause string) (devflow.CascadeOutcome, error) {
		switch node.ModulePath {
		case "github.com/test/slow":
			select {
			case <-slowRelease:
			case <-time.After(2 * time.Second):
			}
			slowDone.Store(true)
		case "github.com/test/fastdep":
			if !slowDone.Load() {
				fastDepStartedBeforeSlowDone.Store(true)
			}
			close(slowRelease)
		}
		return devflow.CascadeOutcome{Status: devflow.CascadeStatusPublished, Version: "v1.0.1"}, nil
	})
	defer g.SetCascadeProcessFn(nil)

	report := g.RunCascade("github.com/test/root", "v1.0.0", "", tmp)
	if len(report.Entries) != 3 {
		t.Fatalf("expected 3 entries; got %d", len(report.Entries))
	}
	if !fastDepStartedBeforeSlowDone.Load() {
		t.Errorf("expected fastdep to start before slow sibling finished (DAG ready-queue without level barrier)")
	}
}

func TestCascadeGate_SkipsGoGenerateWithoutDirective(t *testing.T) {
	run := func(t *testing.T, withDirective bool) bool {
		t.Helper()
		tmp := t.TempDir()
		depDir, _ := initChainRepo(t, tmp, "dep", "github.com/test/dep",
			"module github.com/test/dep\n\ngo 1.20\n\nrequire github.com/test/lib v0.1.0\n", "v0.1.0")
		if withDirective {
			_ = os.WriteFile(filepath.Join(depDir, "gen.go"), []byte("package dep\n\n//go:generate echo ok\n"), 0o644)
			for _, args := range [][]string{{"add", "gen.go"}, {"commit", "-m", "add gen"}} {
				cmd := exec.Command("git", args...)
				cmd.Dir = depDir
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
		}

		var ranGenerate atomic.Bool
		orig := command.Exec
		t.Cleanup(func() { command.Exec = orig })
		command.Exec = func(name string, args ...string) *exec.Cmd {
			joined := strings.Join(args, " ")
			switch name {
			case "go":
				if joined == "version" {
					return exec.Command("echo", "go version go1.20 linux/amd64")
				}
				if joined == "mod tidy" {
					return exec.Command("bash", "-c", "echo '// tidy' >> go.mod")
				}
				if strings.HasPrefix(joined, "generate ") {
					ranGenerate.Store(true)
				}
				return exec.Command("true")
			case "gotest":
				return exec.Command("echo", "tests ok")
			}
			return orig(name, args...)
		}

		g := newGoHandlerWithMockBackup(t, &MockGitClient{})
		g.SetConsoleOutput(func(string) {})
		g.SetRetryConfig(time.Millisecond, 1)
		if _, err := g.UpdateDependentModule(depDir, []gitmod.DepBump{{ModulePath: "github.com/test/lib", NewVersion: "v0.1.1"}}, "feat: x"); err != nil {
			t.Fatalf("UpdateDependentModule failed: %v", err)
		}
		return ranGenerate.Load()
	}

	if run(t, false) {
		t.Errorf("expected go generate to be skipped when repo has no //go:generate directive")
	}
	if !run(t, true) {
		t.Errorf("expected go generate to run when repo has a //go:generate directive")
	}
}
