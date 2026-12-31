package devflow_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"webtyp.com/devflow"
	gitmod "webtyp.com/git"
)

// testCreateGoModule duplicated here because I cannot access it from other files easily in this env it seems?
// Actually it is in helpers_test.go, but maybe the test run didn't include it.
func localTestCreateGoModule(moduleName string) (dir string, cleanup func()) {
	dir, _ = os.MkdirTemp("", "gitgo-gomod-")

	// Create go.mod
	gomod := "module " + moduleName + "\n\ngo 1.20\n"
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte(gomod), 0644)

	// Create main.go
	main := "package main\n\nfunc main() {}\n"
	os.WriteFile(filepath.Join(dir, "main.go"), []byte(main), 0644)

	cleanup = func() {
		os.RemoveAll(dir)
	}

	return dir, cleanup
}

func TestInternalSubmoduleHandling(t *testing.T) {
	// 1. Create a parent module and an internal submodule
	tmpDir, cleanup := localTestCreateGoModule("github.com/parent")
	defer cleanup()

	subDir := filepath.Join(tmpDir, "sub")
	os.MkdirAll(subDir, 0755)

	subModContent := "module github.com/parent/sub\n\ngo 1.20\n\nrequire github.com/parent v0.0.1\nreplace github.com/parent => ../\n"
	os.WriteFile(filepath.Join(subDir, "go.mod"), []byte(subModContent), 0644)
	os.WriteFile(filepath.Join(subDir, "main.go"), []byte("package sub\n"), 0644)

	git, _ := gitmod.NewGit()
	git.SetRootDir(tmpDir)

	gh, _ := devflow.NewGo(git)
	gh.SetRootDir(tmpDir)

	// 2. BuildDependentGraph should EXCLUDE internal submodules
	nodes, err := gh.BuildDependentGraph("github.com/parent", tmpDir)
	if err != nil {
		t.Fatalf("BuildDependentGraph failed: %v", err)
	}

	for _, node := range nodes {
		if node.Dir == tmpDir || strings.HasPrefix(node.Dir, tmpDir+string(filepath.Separator)) {
			t.Errorf("Internal submodule %s should be excluded from dependents", node.Dir)
		}
	}

	// 3. EnsureReplace should add/keep replace parent => ../
	gomod := devflow.NewGoModHandler()
	gomod.SetRootDir(subDir)

	// Should keep existing
	changed := gomod.EnsureReplace("github.com/parent", "../")
	if changed {
		t.Error("EnsureReplace should not report change when replace already exists correctly")
	}

	// Should add if missing
	os.WriteFile(filepath.Join(subDir, "go.mod"), []byte("module github.com/parent/sub\n\ngo 1.20\n\nrequire github.com/parent v0.0.1\n"), 0644)
	gomod = devflow.NewGoModHandler()
	gomod.SetRootDir(subDir)
	changed = gomod.EnsureReplace("github.com/parent", "../")
	if !changed {
		t.Error("EnsureReplace should report change when adding missing replace")
	}
	gomod.Save()

	content, _ := os.ReadFile(filepath.Join(subDir, "go.mod"))
	if !strings.Contains(string(content), "replace github.com/parent => ../") {
		t.Errorf("go.mod missing expected replace. Got:\n%s", string(content))
	}

	// Test with replace block
	os.WriteFile(filepath.Join(subDir, "go.mod"), []byte("module github.com/parent/sub\n\ngo 1.20\n\nreplace (\n\tgithub.com/other => ./other\n)\n"), 0644)
	gomod = devflow.NewGoModHandler()
	gomod.SetRootDir(subDir)
	changed = gomod.EnsureReplace("github.com/parent", "../")
	if !changed {
		t.Error("EnsureReplace should report change when adding to block")
	}
	gomod.Save()
	content, _ = os.ReadFile(filepath.Join(subDir, "go.mod"))
	if strings.Contains(string(content), "replace github.com/parent => ../") {
		t.Errorf("Should not contain 'replace' keyword inside block, got:\n%s", string(content))
	}
	if !strings.Contains(string(content), "github.com/parent => ../") {
		t.Errorf("Block should contain module path, got:\n%s", string(content))
	}
}

func runGitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// setupSubmoduleRepo creates a workspace containing a repo with a publishable
// stories/ submodule, a private tests/ submodule, a local bare remote, and an
// external consumer depending on the stories/ submodule.
func setupSubmoduleRepo(t *testing.T) (ws, repoDir, bareDir string) {
	t.Helper()
	ws = t.TempDir()
	bareDir = filepath.Join(ws, "origin.git")
	repoDir = filepath.Join(ws, "mod")
	consumerDir := filepath.Join(ws, "consumer")

	os.MkdirAll(bareDir, 0o755)
	runGitIn(t, bareDir, "init", "--bare", "-b", "main")

	os.MkdirAll(filepath.Join(repoDir, "stories"), 0o755)
	os.MkdirAll(filepath.Join(repoDir, "tests"), 0o755)
	os.MkdirAll(consumerDir, 0o755)

	runGitIn(t, repoDir, "init", "-b", "main")
	runGitIn(t, repoDir, "config", "user.name", "Test")
	runGitIn(t, repoDir, "config", "user.email", "t@t.com")
	runGitIn(t, repoDir, "remote", "add", "origin", bareDir)

	os.WriteFile(filepath.Join(repoDir, "go.mod"), []byte("module github.com/test/mod\n\ngo 1.24\n"), 0o644)
	os.WriteFile(filepath.Join(repoDir, "mod.go"), []byte("package mod\n"), 0o644)
	os.WriteFile(filepath.Join(repoDir, "stories", "go.mod"), []byte("module github.com/test/mod/stories\n\ngo 1.24\n\nrequire github.com/test/mod v0.0.1\nreplace github.com/test/mod => ../\n"), 0o644)
	os.WriteFile(filepath.Join(repoDir, "stories", "stories.go"), []byte("package stories\n"), 0o644)
	os.WriteFile(filepath.Join(repoDir, "tests", "go.mod"), []byte("module github.com/test/mod/tests\n\ngo 1.24\n\nrequire github.com/test/mod v0.0.1\nreplace github.com/test/mod => ../\n"), 0o644)
	os.WriteFile(filepath.Join(repoDir, "tests", "mod_test.go"), []byte("package tests\n"), 0o644)

	os.WriteFile(filepath.Join(consumerDir, "go.mod"), []byte("module github.com/test/consumer\n\ngo 1.24\n\nrequire github.com/test/mod/stories v0.0.1\n"), 0o644)
	os.WriteFile(filepath.Join(consumerDir, "main.go"), []byte("package main\n"), 0o644)

	return ws, repoDir, bareDir
}

func TestPush_TagsAndCascadesPublishableSubmodule(t *testing.T) {
	t.Setenv("GOPROXY", "off")
	ws, repoDir, bareDir := setupSubmoduleRepo(t)
	defer testChdir(t, repoDir)()

	git, err := gitmod.NewGit()
	if err != nil {
		t.Fatalf("NewGit: %v", err)
	}
	git.SetRootDir(repoDir)
	gh, err := devflow.NewGo(git)
	if err != nil {
		t.Fatalf("NewGo: %v", err)
	}
	gh.SetRootDir(repoDir)
	gh.SetRetryConfig(time.Millisecond, 1)

	var console []string
	gh.SetConsoleOutput(func(s string) { console = append(console, s) })

	res, err := gh.Push("feat: initial release", "", true, true, false, true, false, true, ws)
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	if res.Tag != "v0.0.1" {
		t.Fatalf("Tag = %q, want v0.0.1", res.Tag)
	}

	remoteTags := runGitIn(t, bareDir, "tag", "-l")
	if !strings.Contains(remoteTags, "stories/v0.0.1") {
		t.Errorf("remote missing stories/v0.0.1; got tags:\n%s", remoteTags)
	}
	if strings.Contains(remoteTags, "tests/v0.0.1") {
		t.Errorf("private tests/ submodule must not be tagged; got tags:\n%s", remoteTags)
	}
	// consumer depends only on github.com/test/mod/stories, so reaching WaitForVersionAvailable
	// proves cascadeSubmodules invoked the cascade for the submodule.
	if !strings.Contains(strings.Join(console, "\n"), "v0.0.1") {
		t.Errorf("expected submodule cascade to run for stories@v0.0.1, got console:\n%v", console)
	}
}

func TestPush_MissingSubmoduleTagOnTaggedHeadPublishesIt(t *testing.T) {
	t.Setenv("GOPROXY", "off")
	ws, repoDir, bareDir := setupSubmoduleRepo(t)
	runGitIn(t, repoDir, "add", ".")
	runGitIn(t, repoDir, "commit", "-m", "init")
	runGitIn(t, repoDir, "tag", "v0.0.1")
	runGitIn(t, repoDir, "push", "-u", "origin", "main", "v0.0.1")

	defer testChdir(t, repoDir)()
	git, _ := gitmod.NewGit()
	git.SetRootDir(repoDir)
	gh, _ := devflow.NewGo(git)
	gh.SetRootDir(repoDir)
	gh.SetRetryConfig(time.Millisecond, 1)

	var console []string
	gh.SetConsoleOutput(func(s string) { console = append(console, s) })

	res, err := gh.Push("chore: publish stories", "", true, true, false, true, false, true, ws)
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	if res.Summary == "Nothing to push" {
		t.Fatalf("Push returned %q even though stories/v0.0.1 was missing", res.Summary)
	}

	remoteTags := runGitIn(t, bareDir, "tag", "-l")
	if !strings.Contains(remoteTags, "stories/v0.0.1") {
		t.Errorf("remote missing stories/v0.0.1; got tags:\n%s", remoteTags)
	}
	if !strings.Contains(strings.Join(console, "\n"), "v0.0.1") {
		t.Errorf("expected submodule cascade to run for stories@v0.0.1, got console:\n%v", console)
	}
}

// The cascade publishes a nested module from its own folder: Go finds it only under stories/<version>.
func TestPush_FromANestedModuleTagsItWithItsPath(t *testing.T) {
	t.Setenv("GOPROXY", "off")
	ws, repoDir, bareDir := setupSubmoduleRepo(t)
	nested := func(name string) string { return filepath.Join(repoDir, name) }
	for _, name := range []string{"stories", "tests"} {
		os.WriteFile(filepath.Join(nested(name), "go.mod"), []byte("module github.com/test/mod/"+name+"\n\ngo 1.24\n"), 0o644)
	}
	runGitIn(t, repoDir, "add", ".")
	runGitIn(t, repoDir, "commit", "-m", "init")
	runGitIn(t, repoDir, "tag", "v0.0.1")
	runGitIn(t, repoDir, "tag", "stories/v0.0.1")
	runGitIn(t, repoDir, "push", "-u", "origin", "main", "v0.0.1", "stories/v0.0.1")

	for _, name := range []string{"stories", "tests"} {
		os.WriteFile(filepath.Join(nested(name), "changed.go"), []byte("package "+name+"\n"), 0o644)
		restore := testChdir(t, nested(name))
		git, err := gitmod.NewGit()
		if err != nil {
			t.Fatal(err)
		}
		git.SetRootDir(nested(name))
		gh, err := devflow.NewGo(git)
		if err != nil {
			t.Fatal(err)
		}
		gh.SetRootDir(nested(name))
		gh.SetRetryConfig(time.Millisecond, 1)
		gh.SetConsoleOutput(func(string) {})
		res, err := gh.Push("deps: update "+name, "", true, true, true, true, false, true, ws)
		restore()
		if err != nil {
			t.Fatalf("Push from %s: %v", name, err)
		}
		tags := strings.Fields(runGitIn(t, bareDir, "tag", "-l"))
		if got := slices.Contains(tags, name+"/"+res.Tag); got != (name == "stories") {
			t.Errorf("%s/%s on the remote = %v; tags: %v", name, res.Tag, got, tags)
		}
	}
}

func TestCascadeHead_PicksRootTagOverSubmoduleTag(t *testing.T) {
	t.Setenv("GOPROXY", "off")
	ws, repoDir, _ := setupSubmoduleRepo(t)
	runGitIn(t, repoDir, "add", ".")
	runGitIn(t, repoDir, "commit", "-m", "init")
	runGitIn(t, repoDir, "tag", "v0.0.1")
	runGitIn(t, repoDir, "tag", "stories/v0.0.1")

	defer testChdir(t, repoDir)()
	git, _ := gitmod.NewGit()
	git.SetRootDir(repoDir)
	gh, _ := devflow.NewGo(git)
	gh.SetRootDir(repoDir)
	gh.SetRetryConfig(time.Millisecond, 1)

	var console []string
	gh.SetConsoleOutput(func(s string) { console = append(console, s) })

	res, err := gh.CascadeHead(ws)
	if err != nil {
		t.Fatalf("CascadeHead: %v", err)
	}
	if res.Tag != "v0.0.1" {
		t.Fatalf("Tag = %q, want v0.0.1 (not stories/v0.0.1)", res.Tag)
	}
	if !strings.Contains(strings.Join(console, "\n"), "v0.0.1") {
		t.Errorf("expected submodule cascade to run for stories@v0.0.1, got console:\n%v", console)
	}
}
