package devflow_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"webtyp.com/devflow"
)

// gopush --cascade-only recovers a cascade that did not run: it takes the version already
// tagged at HEAD and publishes nothing of the module itself.

func TestCascadeHead_UsesTheTagAtHead(t *testing.T) {
	_, lib := ownReplacesWorkspace(t) // lib is tagged v1.2.3 at HEAD
	defer testChdir(t, lib)()
	g := newGoHandlerWithMockBackup(t, &MockGitClient{latestTag: "v1.2.3"})

	// An empty search path holds no dependents: the cascade ends before reaching the proxy.
	res, err := g.CascadeHead(t.TempDir())
	if err != nil {
		t.Fatalf("CascadeHead: %v", err)
	}
	if res.Tag != "v1.2.3" {
		t.Fatalf("Tag = %q, want v1.2.3 (the tag at HEAD)", res.Tag)
	}
}

func TestCascadeHead_RefusesAnUntaggedHead(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "t@t.com"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module github.com/test/untagged\n\ngo 1.20\n"), 0o644)
	if out, err := exec.Command("git", "-C", dir, "add", ".").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "-C", dir, "commit", "-m", "init").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
	defer testChdir(t, dir)()
	g := newGoHandlerWithMockBackup(t, &MockGitClient{latestTag: "v0.0.0"})

	if _, err := g.CascadeHead(t.TempDir()); err == nil || err.Error() != devflow.ErrCascadeNoHeadTag {
		t.Fatalf("err = %v, want %q", err, devflow.ErrCascadeNoHeadTag)
	}
}
