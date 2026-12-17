package devflow_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"webtyp.com/command"
	"webtyp.com/devflow"
	gitmod "webtyp.com/git"
)

func initChainRepo(t *testing.T, root, name, modPath, goModBody, initialTag string) (dir, remote string) {
	t.Helper()
	remote = filepath.Join(root, name+".git")
	dir = filepath.Join(root, name)
	for _, d := range []string{remote, dir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	runGit := func(d string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", d}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, d, err, out)
		}
	}
	runGit(remote, "init", "--bare", "-b", "main")
	runGit(dir, "init", "-b", "main")
	runGit(dir, "config", "user.name", "Test")
	runGit(dir, "config", "user.email", "t@t.com")
	if goModBody == "" {
		goModBody = "module " + modPath + "\n\ngo 1.20\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goModBody), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".go"), []byte("package "+name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(dir, "add", ".")
	runGit(dir, "commit", "-m", "init")
	runGit(dir, "remote", "add", "origin", remote)
	if initialTag != "" {
		runGit(dir, "tag", initialTag)
		runGit(dir, "push", "-u", "origin", "main", "--tags")
	} else {
		runGit(dir, "push", "-u", "origin", "main")
	}
	return dir, remote
}

func remoteTags(t *testing.T, remote string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", remote, "tag", "--list").CombinedOutput()
	if err != nil {
		t.Fatalf("git tag in %s: %v\n%s", remote, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newRealGoForDir(t *testing.T, dir string) (*devflow.Go, *[]string) {
	t.Helper()
	git, err := gitmod.NewGit()
	if err != nil {
		t.Fatalf("NewGit: %v", err)
	}
	git.SetRootDir(dir)
	g := newGoHandlerWithMockBackup(t, git)
	g.SetRootDir(dir)
	var lines []string
	g.SetConsoleOutput(func(s string) { lines = append(lines, s) })
	return g, &lines
}

func TestReplaceChain_LinearOrder(t *testing.T) {
	root := t.TempDir()
	dom, domRemote := initChainRepo(t, root, "dom", "github.com/test/dom", "", "v0.1.0")
	layout, layoutRemote := initChainRepo(t, root, "layout", "github.com/test/layout",
		"module github.com/test/layout\n\ngo 1.20\n\nrequire github.com/test/dom v0.1.0\n\nreplace github.com/test/dom => ../dom\n", "v0.2.0")
	app, appRemote := initChainRepo(t, root, "app", "github.com/test/app",
		"module github.com/test/app\n\ngo 1.20\n\nrequire github.com/test/layout v0.2.0\n\nreplace github.com/test/layout => ../layout\n", "v0.3.0")

	_ = os.WriteFile(filepath.Join(dom, "change.go"), []byte("package dom\n"), 0o644)
	_ = os.WriteFile(filepath.Join(layout, "change.go"), []byte("package layout\n"), 0o644)
	_ = os.WriteFile(filepath.Join(app, "change.go"), []byte("package app\n"), 0o644)

	goCommandsMocked(t)
	defer testChdir(t, app)()
	g, lines := newRealGoForDir(t, app)

	if _, err := g.Push("feat: chain publish", "", true, true, true, true, false, false, root); err != nil {
		t.Fatalf("Push failed: %v", err)
	}

	if !strings.Contains(remoteTags(t, domRemote), "v0.1.1") {
		t.Errorf("dom must be published first at v0.1.1; tags: %s", remoteTags(t, domRemote))
	}
	if !strings.Contains(remoteTags(t, layoutRemote), "v0.2.1") {
		t.Errorf("layout must be published second at v0.2.1; tags: %s", remoteTags(t, layoutRemote))
	}
	if !strings.Contains(remoteTags(t, appRemote), "v0.3.1") {
		t.Errorf("app must be published last at v0.3.1; tags: %s", remoteTags(t, appRemote))
	}

	layoutMod, _ := os.ReadFile(filepath.Join(layout, "go.mod"))
	if strings.Contains(string(layoutMod), "replace github.com/test/dom") || !strings.Contains(string(layoutMod), "github.com/test/dom v0.1.1") {
		t.Errorf("layout go.mod must drop replace and pin dom v0.1.1:\n%s", layoutMod)
	}
	appMod, _ := os.ReadFile(filepath.Join(app, "go.mod"))
	if strings.Contains(string(appMod), "replace github.com/test/layout") || !strings.Contains(string(appMod), "github.com/test/layout v0.2.1") {
		t.Errorf("app go.mod must drop replace and pin layout v0.2.1:\n%s", appMod)
	}

	joined := strings.Join(*lines, "\n")
	if !strings.Contains(joined, "Publish order:") {
		t.Errorf("expected compact publish order header in output, got:\n%s", joined)
	}
}

func TestReplaceChain_CycleAbortsBeforePublishing(t *testing.T) {
	root := t.TempDir()
	a, aRemote := initChainRepo(t, root, "moda", "github.com/test/moda",
		"module github.com/test/moda\n\ngo 1.20\n\nreplace github.com/test/modb => ../modb\n", "v0.1.0")
	b, bRemote := initChainRepo(t, root, "modb", "github.com/test/modb",
		"module github.com/test/modb\n\ngo 1.20\n\nreplace github.com/test/moda => ../moda\n", "v0.1.0")
	_ = os.WriteFile(filepath.Join(a, "wip.go"), []byte("package moda\n"), 0o644)
	_ = os.WriteFile(filepath.Join(b, "wip.go"), []byte("package modb\n"), 0o644)

	goCommandsMocked(t)
	defer testChdir(t, a)()
	g, _ := newRealGoForDir(t, a)

	_, err := g.Push("feat: cycle", "", true, true, true, true, false, false, root)
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("expected cycle error, got: %v", err)
	}
	if strings.Contains(remoteTags(t, aRemote), "v0.1.1") || strings.Contains(remoteTags(t, bRemote), "v0.1.1") {
		t.Error("cycle must abort pre-flight before publishing any repo")
	}
}

func TestReplaceChain_DiamondOrder(t *testing.T) {
	root := t.TempDir()
	dom, domRemote := initChainRepo(t, root, "dom", "github.com/test/dom", "", "v0.1.0")
	layout, layoutRemote := initChainRepo(t, root, "layout", "github.com/test/layout",
		"module github.com/test/layout\n\ngo 1.20\n\nrequire github.com/test/dom v0.1.0\n\nreplace github.com/test/dom => ../dom\n", "v0.2.0")
	auth, authRemote := initChainRepo(t, root, "auth", "github.com/test/auth",
		"module github.com/test/auth\n\ngo 1.20\n\nrequire github.com/test/dom v0.1.0\n\nreplace github.com/test/dom => ../dom\n", "v0.3.0")
	app, appRemote := initChainRepo(t, root, "app", "github.com/test/app",
		"module github.com/test/app\n\ngo 1.20\n\nrequire (\n\tgithub.com/test/layout v0.2.0\n\tgithub.com/test/auth v0.3.0\n)\n\nreplace github.com/test/layout => ../layout\nreplace github.com/test/auth => ../auth\n", "v0.4.0")

	_ = os.WriteFile(filepath.Join(dom, "change.go"), []byte("package dom\n"), 0o644)
	_ = os.WriteFile(filepath.Join(layout, "change.go"), []byte("package layout\n"), 0o644)
	_ = os.WriteFile(filepath.Join(auth, "change.go"), []byte("package auth\n"), 0o644)
	_ = os.WriteFile(filepath.Join(app, "change.go"), []byte("package app\n"), 0o644)

	goCommandsMocked(t)
	defer testChdir(t, app)()
	g, lines := newRealGoForDir(t, app)

	if _, err := g.Push("feat: diamond", "", true, true, true, true, false, false, root); err != nil {
		t.Fatalf("Push failed: %v", err)
	}

	domTags := remoteTags(t, domRemote)
	if !strings.Contains(domTags, "v0.1.1") || strings.Contains(domTags, "v0.1.2") {
		t.Errorf("dom must be published exactly once at v0.1.1; tags: %s", domTags)
	}
	if !strings.Contains(remoteTags(t, layoutRemote), "v0.2.1") {
		t.Errorf("layout must be published at v0.2.1; tags: %s", remoteTags(t, layoutRemote))
	}
	if !strings.Contains(remoteTags(t, authRemote), "v0.3.1") {
		t.Errorf("auth must be published at v0.3.1; tags: %s", remoteTags(t, authRemote))
	}
	if !strings.Contains(remoteTags(t, appRemote), "v0.4.1") {
		t.Errorf("app must be published at v0.4.1; tags: %s", remoteTags(t, appRemote))
	}

	layoutMod, _ := os.ReadFile(filepath.Join(layout, "go.mod"))
	if !strings.Contains(string(layoutMod), "github.com/test/dom v0.1.1") {
		t.Errorf("layout must pin dom v0.1.1:\n%s", layoutMod)
	}
	authMod, _ := os.ReadFile(filepath.Join(auth, "go.mod"))
	if !strings.Contains(string(authMod), "github.com/test/dom v0.1.1") {
		t.Errorf("auth must pin dom v0.1.1:\n%s", authMod)
	}
	appMod, _ := os.ReadFile(filepath.Join(app, "go.mod"))
	if !strings.Contains(string(appMod), "github.com/test/layout v0.2.1") || !strings.Contains(string(appMod), "github.com/test/auth v0.3.1") {
		t.Errorf("app must pin layout v0.2.1 and auth v0.3.1:\n%s", appMod)
	}

	joined := strings.Join(*lines, "\n")
	if strings.Count(joined, "📦 dom →") != 1 {
		t.Errorf("expected dom to be published once in compact output:\n%s", joined)
	}
}

func TestReplaceChain_SubmoduleReplacePublishedFirst(t *testing.T) {
	root := t.TempDir()
	lib, libRemote := initChainRepo(t, root, "lib", "github.com/test/lib", "", "v0.1.0")
	app, appRemote := initChainRepo(t, root, "app", "github.com/test/app",
		"module github.com/test/app\n\ngo 1.20\n", "v0.2.0")

	testsDir := filepath.Join(app, "tests")
	if err := os.MkdirAll(testsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(testsDir, "go.mod"), []byte(
		"module github.com/test/app/tests\n\ngo 1.20\n\n"+
			"require (\n\tgithub.com/test/app v0.2.0\n\tgithub.com/test/lib v0.1.0\n)\n\n"+
			"replace github.com/test/app => ..\n\nreplace github.com/test/lib => ../../lib\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(testsDir, "x_test.go"), []byte("package tests\n"), 0o644)
	_ = os.WriteFile(filepath.Join(lib, "change.go"), []byte("package lib\n"), 0o644)

	goCommandsMocked(t)
	defer testChdir(t, app)()
	g, _ := newRealGoForDir(t, app)

	if _, err := g.Push("feat: sub", "", true, true, true, true, false, false, root); err != nil {
		t.Fatalf("Push failed: %v", err)
	}

	if !strings.Contains(remoteTags(t, libRemote), "v0.1.1") {
		t.Errorf("lib must be published first at v0.1.1; tags: %s", remoteTags(t, libRemote))
	}
	if !strings.Contains(remoteTags(t, appRemote), "v0.2.1") {
		t.Errorf("app must be published at v0.2.1; tags: %s", remoteTags(t, appRemote))
	}

	testsMod, _ := os.ReadFile(filepath.Join(testsDir, "go.mod"))
	if strings.Contains(string(testsMod), "replace github.com/test/lib") || !strings.Contains(string(testsMod), "github.com/test/lib v0.1.1") {
		t.Errorf("app/tests/go.mod must drop replace and pin lib v0.1.1:\n%s", testsMod)
	}
	if !strings.Contains(string(testsMod), "replace github.com/test/app => ..") {
		t.Errorf("app/tests/go.mod must keep self-replace:\n%s", testsMod)
	}
}

func TestReplaceChain_ExplicitTagAppliesOnlyToRoot(t *testing.T) {
	root := t.TempDir()
	lib, libRemote := initChainRepo(t, root, "lib", "github.com/test/lib", "", "v0.1.0")
	app, appRemote := initChainRepo(t, root, "app", "github.com/test/app",
		"module github.com/test/app\n\ngo 1.20\n\nrequire github.com/test/lib v0.1.0\n\nreplace github.com/test/lib => ../lib\n", "v1.0.0")

	_ = os.WriteFile(filepath.Join(lib, "change.go"), []byte("package lib\n"), 0o644)
	_ = os.WriteFile(filepath.Join(app, "change.go"), []byte("package app\n"), 0o644)

	goCommandsMocked(t)
	defer testChdir(t, app)()
	g, _ := newRealGoForDir(t, app)

	if _, err := g.Push("feat: release", "v2.0.0", true, true, true, true, false, false, root); err != nil {
		t.Fatalf("Push failed: %v", err)
	}

	libTags := remoteTags(t, libRemote)
	if !strings.Contains(libTags, "v0.1.1") || strings.Contains(libTags, "v2.0.0") {
		t.Errorf("lib must receive auto-generated v0.1.1, not v2.0.0; tags: %s", libTags)
	}
	if !strings.Contains(remoteTags(t, appRemote), "v2.0.0") {
		t.Errorf("app must receive explicit tag v2.0.0; tags: %s", remoteTags(t, appRemote))
	}
}

func TestReplaceChain_UnpushedLocalTagPushesWithoutNewCommit(t *testing.T) {
	root := t.TempDir()
	lib, libRemote := initChainRepo(t, root, "lib", "github.com/test/lib", "", "v0.1.0")
	// Add a commit and a local tag v0.1.1 on lib HEAD without pushing it to origin
	_ = os.WriteFile(filepath.Join(lib, "next.go"), []byte("package lib\n"), 0o644)
	if out, err := exec.Command("git", "-C", lib, "add", ".").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "-C", lib, "commit", "-m", "next").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "-C", lib, "push", "origin", "main").CombinedOutput(); err != nil {
		t.Fatalf("git push main: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "-C", lib, "tag", "v0.1.1").CombinedOutput(); err != nil {
		t.Fatalf("git tag: %v\n%s", err, out)
	}
	headBefore, _ := exec.Command("git", "-C", lib, "rev-parse", "HEAD").Output()

	app, appRemote := initChainRepo(t, root, "app", "github.com/test/app",
		"module github.com/test/app\n\ngo 1.20\n\nrequire github.com/test/lib v0.1.0\n\nreplace github.com/test/lib => ../lib\n", "v0.2.0")

	goCommandsMocked(t)
	defer testChdir(t, app)()
	g, _ := newRealGoForDir(t, app)

	if _, err := g.Push("feat: push tag", "", true, true, true, true, false, false, root); err != nil {
		t.Fatalf("Push failed: %v", err)
	}

	headAfter, _ := exec.Command("git", "-C", lib, "rev-parse", "HEAD").Output()
	if string(headBefore) != string(headAfter) {
		t.Errorf("clean lib with unpushed local tag must not create a new commit")
	}
	if !strings.Contains(remoteTags(t, libRemote), "v0.1.1") {
		t.Errorf("lib must push existing local tag v0.1.1 to origin; tags: %s", remoteTags(t, libRemote))
	}
	if !strings.Contains(remoteTags(t, appRemote), "v0.2.1") {
		t.Errorf("app must be published at v0.2.1; tags: %s", remoteTags(t, appRemote))
	}
	appMod, _ := os.ReadFile(filepath.Join(app, "go.mod"))
	if !strings.Contains(string(appMod), "github.com/test/lib v0.1.1") {
		t.Errorf("app must pin lib v0.1.1:\n%s", appMod)
	}
}

func TestReplaceChain_MissingTargetAbortsBeforePublishing(t *testing.T) {
	root := t.TempDir()
	dom, domRemote := initChainRepo(t, root, "dom", "github.com/test/dom", "", "v0.1.0")
	app, _ := initChainRepo(t, root, "app", "github.com/test/app",
		"module github.com/test/app\n\ngo 1.20\n\nrequire (\n\tgithub.com/test/dom v0.1.0\n\tgithub.com/test/ghost v0.1.0\n)\n\nreplace github.com/test/dom => ../dom\nreplace github.com/test/ghost => ../does-not-exist\n", "v0.2.0")

	_ = os.WriteFile(filepath.Join(dom, "change.go"), []byte("package dom\n"), 0o644)

	goCommandsMocked(t)
	defer testChdir(t, app)()
	g, _ := newRealGoForDir(t, app)

	_, err := g.Push("feat: missing", "", true, true, true, true, false, false, root)
	if err == nil || (!strings.Contains(err.Error(), "ghost") && !strings.Contains(err.Error(), "does-not-exist")) {
		t.Fatalf("expected error naming ghost / does-not-exist, got: %v", err)
	}
	if strings.Contains(remoteTags(t, domRemote), "v0.1.1") {
		t.Errorf("dom must NOT be published when pre-flight fails")
	}
}

func TestReplaceChain_ActiveSessionAbortsBeforePublishing(t *testing.T) {
	root := t.TempDir()
	dom, domRemote := initChainRepo(t, root, "dom", "github.com/test/dom", "", "v0.1.0")
	layout, layoutRemote := initChainRepo(t, root, "layout", "github.com/test/layout", "", "v0.2.0")
	app, _ := initChainRepo(t, root, "app", "github.com/test/app",
		"module github.com/test/app\n\ngo 1.20\n\nrequire (\n\tgithub.com/test/dom v0.1.0\n\tgithub.com/test/layout v0.2.0\n)\n\nreplace github.com/test/dom => ../dom\nreplace github.com/test/layout => ../layout\n", "v0.3.0")

	_ = os.WriteFile(filepath.Join(dom, "change.go"), []byte("package dom\n"), 0o644)
	_ = os.WriteFile(filepath.Join(layout, "change.go"), []byte("package layout\n"), 0o644)
	docsDir := filepath.Join(layout, "docs")
	_ = os.MkdirAll(docsDir, 0o755)
	_ = os.WriteFile(filepath.Join(docsDir, "PLAN.md"), []byte("---\nPLAN: feat: active\nSTATUS: running\n---\n# Active\n"), 0o644)

	goCommandsMocked(t)
	defer testChdir(t, app)()
	g, _ := newRealGoForDir(t, app)

	_, err := g.Push("feat: blocked", "", true, true, true, true, false, false, root)
	if err == nil || !strings.Contains(err.Error(), "layout") {
		t.Fatalf("expected active session error naming layout, got: %v", err)
	}
	if strings.Contains(remoteTags(t, domRemote), "v0.1.1") || strings.Contains(remoteTags(t, layoutRemote), "v0.2.1") {
		t.Errorf("neither dom nor layout must be published when pre-flight detects active session")
	}
}

func TestReplaceChain_MidChainFailureStopsAndReports(t *testing.T) {
	root := t.TempDir()
	dom, domRemote := initChainRepo(t, root, "dom", "github.com/test/dom", "", "v0.1.0")
	layout, layoutRemote := initChainRepo(t, root, "layout", "github.com/test/layout",
		"module github.com/test/layout\n\ngo 1.20\n\nrequire github.com/test/dom v0.1.0\n\nreplace github.com/test/dom => ../dom\n", "v0.2.0")
	app, appRemote := initChainRepo(t, root, "app", "github.com/test/app",
		"module github.com/test/app\n\ngo 1.20\n\nrequire github.com/test/layout v0.2.0\n\nreplace github.com/test/layout => ../layout\n", "v0.3.0")

	_ = os.WriteFile(filepath.Join(dom, "change.go"), []byte("package dom\n"), 0o644)
	_ = os.WriteFile(filepath.Join(layout, "change.go"), []byte("package layout\n"), 0o644)
	_ = os.WriteFile(filepath.Join(app, "change.go"), []byte("package app\n"), 0o644)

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
				return exec.Command("sh", "-c", "case \"$PWD\" in */layout) echo 'layout vet failure' >&2; exit 1;; *) exit 0;; esac")
			}
			return exec.Command("true")
		}
		return orig(name, args...)
	}

	defer testChdir(t, app)()
	g, _ := newRealGoForDir(t, app)

	_, err := g.Push("feat: fail mid", "", false, true, true, true, false, false, root)
	if err == nil {
		t.Fatal("expected mid-chain failure error, got nil")
	}
	errStr := err.Error()
	if !strings.Contains(errStr, "layout") || !strings.Contains(errStr, "/tmp/gopush-gate-layout.log") || !strings.Contains(errStr, "app") {
		t.Errorf("error must name failed dep layout, log path /tmp/gopush-gate-layout.log, and pending app; got:\n%s", errStr)
	}
	if !strings.Contains(remoteTags(t, domRemote), "v0.1.1") {
		t.Errorf("dom must remain published at v0.1.1; tags: %s", remoteTags(t, domRemote))
	}
	if strings.Contains(remoteTags(t, layoutRemote), "v0.2.1") {
		t.Errorf("layout must NOT be published after failure")
	}
	if strings.Contains(remoteTags(t, appRemote), "v0.3.1") {
		t.Errorf("app must NOT be published after failure")
	}
}

func TestReplaceChain_ConsolidatedCascadeSinglePass(t *testing.T) {
	root := t.TempDir()
	dom, _ := initChainRepo(t, root, "dom", "github.com/test/dom", "", "v0.1.0")
	layout, _ := initChainRepo(t, root, "layout", "github.com/test/layout",
		"module github.com/test/layout\n\ngo 1.20\n\nrequire github.com/test/dom v0.1.0\n\nreplace github.com/test/dom => ../dom\n", "v0.2.0")
	app, _ := initChainRepo(t, root, "app", "github.com/test/app",
		"module github.com/test/app\n\ngo 1.20\n\nrequire github.com/test/layout v0.2.0\n\nreplace github.com/test/layout => ../layout\n", "v0.3.0")
	_, _ = initChainRepo(t, root, "forms", "github.com/test/forms",
		"module github.com/test/forms\n\ngo 1.20\n\nrequire (\n\tgithub.com/test/dom v0.1.0\n\tgithub.com/test/layout v0.2.0\n)\n", "v0.4.0")

	_ = os.WriteFile(filepath.Join(dom, "change.go"), []byte("package dom\n"), 0o644)
	_ = os.WriteFile(filepath.Join(layout, "change.go"), []byte("package layout\n"), 0o644)
	_ = os.WriteFile(filepath.Join(app, "change.go"), []byte("package app\n"), 0o644)

	goCommandsMocked(t)
	defer testChdir(t, app)()
	g, _ := newRealGoForDir(t, app)

	calls := map[string][]gitmod.DepBump{}
	counts := map[string]int{}
	g.SetCascadeProcessFn(func(node devflow.CascadeNode, bumps []gitmod.DepBump, rootCause string) (devflow.CascadeOutcome, error) {
		counts[node.ModulePath]++
		calls[node.ModulePath] = append([]gitmod.DepBump(nil), bumps...)
		return devflow.CascadeOutcome{Status: devflow.CascadeStatusPublished, Version: "v0.4.1"}, nil
	})

	if _, err := g.Push("feat: wave", "", true, true, false, true, false, false, root); err != nil {
		t.Fatalf("Push failed: %v", err)
	}

	if counts["github.com/test/forms"] != 1 {
		t.Fatalf("forms must be processed exactly once, got %d", counts["github.com/test/forms"])
	}
	for _, excluded := range []string{"github.com/test/dom", "github.com/test/layout", "github.com/test/app"} {
		if counts[excluded] != 0 {
			t.Errorf("%s must not appear as a cascade node, got %d calls", excluded, counts[excluded])
		}
	}
	gotBumps := map[string]string{}
	for _, b := range calls["github.com/test/forms"] {
		gotBumps[b.ModulePath] = b.NewVersion
	}
	if gotBumps["github.com/test/dom"] != "v0.1.1" || gotBumps["github.com/test/layout"] != "v0.2.1" {
		t.Errorf("forms must receive both dom@v0.1.1 and layout@v0.2.1, got %v", gotBumps)
	}
}
