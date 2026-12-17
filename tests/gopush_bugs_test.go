package devflow_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"webtyp.com/command"
	"webtyp.com/devflow"
	gitmod "webtyp.com/git"
)

func TestGoPush_CleanRepoUntaggedHeadCreatesTagAndCascades(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	root := t.TempDir()
	lib, libRemote := initChainRepo(t, root, "lib", "github.com/test/lib", "", "v0.0.1")
	initChainRepo(t, root, "consumer", "github.com/test/consumer",
		"module github.com/test/consumer\n\ngo 1.20\n\nrequire github.com/test/lib v0.0.1\n", "v0.1.0")

	// Add a new committed change on top of v0.0.1 (clean tree, ahead of remote, HEAD has no tag)
	if err := os.WriteFile(filepath.Join(lib, "feat.go"), []byte("package lib\nfunc Feat() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "."}, {"commit", "-m", "feat: ahead"}} {
		cmd := exec.Command("git", append([]string{"-C", lib}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	goCommandsMocked(t)
	defer testChdir(t, lib)()
	g, _ := newRealGoForDir(t, lib)

	var cascadeCalled int32
	g.SetCascadeProcessFn(func(node devflow.CascadeNode, bumps []gitmod.DepBump, rootCause string) (devflow.CascadeOutcome, error) {
		atomic.AddInt32(&cascadeCalled, 1)
		return devflow.CascadeOutcome{Status: devflow.CascadeStatusPublished, Version: "v0.1.1"}, nil
	})
	defer g.SetCascadeProcessFn(nil)

	res, err := g.Push("feat: publish clean untagged", "", true, true, false, true, false, false, root)
	if err != nil {
		t.Fatalf("Push failed: %v", err)
	}
	if res.Tag != "v0.0.2" {
		t.Errorf("expected Tag v0.0.2, got %q (summary=%q)", res.Tag, res.Summary)
	}
	if !strings.Contains(remoteTags(t, libRemote), "v0.0.2") {
		t.Errorf("expected remote to contain v0.0.2; got %s", remoteTags(t, libRemote))
	}
	if atomic.LoadInt32(&cascadeCalled) != 1 {
		t.Errorf("expected cascade to run once; got %d", cascadeCalled)
	}
}

func TestGoPush_FailsIfTagNotCreatedWhenPublishing(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	dir, cleanup := testCreateGoModule("github.com/test/notag")
	defer cleanup()
	defer testChdir(t, dir)()

	goCommandsMocked(t)
	mockGit := &MockGitClient{
		pushResult: gitmod.PushResult{Summary: "✅ Pushed existing commits", Tag: ""},
	}
	g := newGoHandlerWithMockBackup(t, mockGit)

	_, err := g.Push("feat: must fail if no tag", "", true, true, true, true, false, false, "")
	if err == nil {
		t.Fatal("expected error when Push finishes without creating a tag (!skipTag), got nil")
	}
}

func TestWorkspaceWave_SkipsReTestingUnchangedFailedGate(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	root := t.TempDir()
	bad, _ := initChainRepo(t, root, "bad", "github.com/test/bad", "", "v0.1.0")
	app, _ := initChainRepo(t, root, "app", "github.com/test/app",
		"module github.com/test/app\n\ngo 1.20\n\nrequire github.com/test/bad v0.1.0\n\nreplace github.com/test/bad => ../bad\n", "v0.2.0")

	_ = os.WriteFile(filepath.Join(bad, "edit.go"), []byte("package bad\n"), 0o644)
	_ = os.WriteFile(filepath.Join(app, "edit.go"), []byte("package app\n"), 0o644)

	var vetCalls int32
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
				atomic.AddInt32(&vetCalls, 1)
				return exec.Command("sh", "-c", `echo 'bad vet failure' >&2; exit 1`)
			}
			return exec.Command("true")
		}
		return orig(name, args...)
	}

	defer testChdir(t, app)()
	g, _ := newRealGoForDir(t, app)
	g.SetWorkspaceWave(true)
	g.SetCascadeProcessFn(func(node devflow.CascadeNode, bumps []gitmod.DepBump, rootCause string) (devflow.CascadeOutcome, error) {
		return devflow.CascadeOutcome{Status: devflow.CascadeStatusSkipped}, nil
	})
	defer g.SetCascadeProcessFn(nil)

	// 1st run: bad runs vet and fails.
	if _, err := g.Push("feat: try 1", "", false, true, false, true, false, false, root); err == nil {
		t.Fatal("expected 1st run to fail")
	}
	if got := atomic.LoadInt32(&vetCalls); got != 1 {
		t.Fatalf("expected 1 vet call on 1st run; got %d", got)
	}

	// 2nd run with NO changes in bad: must NOT re-run vet, must report previous failure.
	_, err := g.Push("feat: try 2", "", false, true, false, true, false, false, root)
	if err == nil {
		t.Fatal("expected 2nd run to fail")
	}
	if got := atomic.LoadInt32(&vetCalls); got != 1 {
		t.Errorf("expected 2nd run on unchanged failed module to skip re-testing (vetCalls=1); got %d", got)
	}
	if !strings.Contains(err.Error(), "/tmp/gopush-gate-bad.log") {
		t.Errorf("expected cached failure error to reference log path; got:\n%s", err.Error())
	}

	// 3rd run after modifying bad: must re-run vet.
	_ = os.WriteFile(filepath.Join(bad, "edit2.go"), []byte("package bad\n"), 0o644)
	if _, err := g.Push("feat: try 3", "", false, true, false, true, false, false, root); err == nil {
		t.Fatal("expected 3rd run to fail")
	}
	if got := atomic.LoadInt32(&vetCalls); got != 2 {
		t.Errorf("expected 3rd run after edit to re-run vet (vetCalls=2); got %d", got)
	}
}

func TestWorkspaceWave_SkipsUnrelatedRepoWithBrokenReplace(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	root := t.TempDir()
	app, appRemote := initChainRepo(t, root, "app", "github.com/test/app", "", "v0.1.0")
	initChainRepo(t, root, "broken", "github.com/test/broken",
		"module github.com/test/broken\n\ngo 1.20\n\nrequire github.com/test/missing v0.1.0\n\nreplace github.com/test/missing => ../does-not-exist\n", "v0.1.0")

	_ = os.WriteFile(filepath.Join(app, "edit.go"), []byte("package app\n"), 0o644)

	goCommandsMocked(t)
	defer testChdir(t, app)()
	g, lines := newRealGoForDir(t, app)
	g.SetWorkspaceWave(true)
	g.SetCascadeProcessFn(func(node devflow.CascadeNode, bumps []gitmod.DepBump, rootCause string) (devflow.CascadeOutcome, error) {
		return devflow.CascadeOutcome{Status: devflow.CascadeStatusSkipped}, nil
	})
	defer g.SetCascadeProcessFn(nil)

	if _, err := g.Push("feat: skip broken", "", true, true, false, true, false, false, root); err != nil {
		t.Fatalf("Push failed: %v", err)
	}
	if !strings.Contains(remoteTags(t, appRemote), "v0.1.1") {
		t.Errorf("app must publish v0.1.1; got %s", remoteTags(t, appRemote))
	}
	if !strings.Contains(strings.Join(*lines, "\n"), "broken") {
		t.Errorf("expected console output to mention skipped broken repo; got:\n%s", strings.Join(*lines, "\n"))
	}
}
