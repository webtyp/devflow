package devflow_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"webtyp.com/command"
	"webtyp.com/devflow"
	gitmod "webtyp.com/git"
)

// A repo keeps heavy test dependencies in tests/go.mod (skill isomorphic-libraries). A local replace written there
// while a change spans repos must be dropped by the cascade exactly like the one in the root go.mod, or the next
// publish carries it (2026-12-07: rpc, auth and dbsync tagged a tests/go.mod with replaces of router and crud).

// nestedReplacesDependent builds a dependent repo whose root requires mylib and whose tests/go.mod replaces both its
// own module (=> .., legitimate) and mylib (=> ../../mylib, a cross-repo local replace). extraTestsReplace is
// appended to tests/go.mod. The tree has uncommitted work (notes.txt), so the cascade commits deps-only and creates
// no tag: the test is about go.mod, not tagging. It returns the dependent dir and a pointer to the go commands run, each as "dir: args".
func nestedReplacesDependent(t *testing.T, extraTestsReplace string) (depDir string, goCalls *[]string) {
	t.Helper()
	tmp := t.TempDir()
	depDir = filepath.Join(tmp, "myapp")
	tests := filepath.Join(depDir, "tests")
	os.MkdirAll(tests, 0o755)
	os.WriteFile(filepath.Join(depDir, "go.mod"), []byte("module github.com/test/myapp\n\ngo 1.20\n\nrequire github.com/test/mylib v0.0.0\n"), 0o644)
	os.WriteFile(filepath.Join(tests, "go.mod"), []byte("module github.com/test/myapp/tests\n\ngo 1.20\n\n"+
		"require (\n\tgithub.com/test/myapp v0.0.0\n\tgithub.com/test/mylib v0.0.0\n)\n\n"+
		"replace github.com/test/myapp => ..\n\nreplace github.com/test/mylib => ../../mylib\n"+extraTestsReplace), 0o644)

	var mu sync.Mutex
	calls := []string{}
	orig := command.Exec
	t.Cleanup(func() { command.Exec = orig })
	command.Exec = func(name string, args ...string) *exec.Cmd {
		joined := strings.Join(args, " ")
		switch name {
		case "git":
			switch {
			case joined == "rev-parse --show-toplevel":
				return exec.Command("echo", depDir)
			case strings.HasPrefix(joined, "status --porcelain"):
				return exec.Command("echo", " M notes.txt")
			case strings.HasPrefix(joined, "diff"):
				return exec.Command("false")
			}
			return exec.Command("true")
		case "go":
			if joined == "version" {
				return exec.Command("echo", "go version go1.20 linux/amd64")
			}
			if strings.HasPrefix(joined, "list -m -f") {
				return exec.Command("echo", "v0.0.0") // GetCurrentVersion
			}
			cmd := exec.Command("true")
			mu.Lock()
			calls = append(calls, "go "+joined)
			mu.Unlock()
			return cmd
		case "gotest":
			return exec.Command("echo", "tests ok")
		}
		return orig(name, args...)
	}
	return depDir, &calls
}

func TestNestedReplaces_CascadeDropsReplaceInTestModule(t *testing.T) {
	depDir, _ := nestedReplacesDependent(t, "")
	g := newGoHandlerWithMockBackup(t, &MockGitClient{})
	g.SetConsoleOutput(func(string) {})
	g.SetRetryConfig(time.Millisecond, 1)

	if _, err := g.UpdateDependentModule(depDir, []gitmod.DepBump{{ModulePath: "github.com/test/mylib", NewVersion: "v0.0.1"}}, "feat: test"); err != nil {
		t.Fatalf("UpdateDependentModule: %v", err)
	}
	mod, _ := os.ReadFile(filepath.Join(depDir, "tests", "go.mod"))
	if strings.Contains(string(mod), "replace github.com/test/mylib") {
		t.Errorf("the cascade must drop the replace of the published module from tests/go.mod:\n%s", mod)
	}
	if !strings.Contains(string(mod), "replace github.com/test/myapp => ..") {
		t.Errorf("the replace of the dependent's own module must stay:\n%s", mod)
	}
}

func TestNestedReplaces_OtherReplaceInTestModuleGoesDepsOnly(t *testing.T) {
	depDir, _ := nestedReplacesDependent(t, "\nreplace github.com/test/other => ../../other\n")
	g := newGoHandlerWithMockBackup(t, &MockGitClient{})
	g.SetConsoleOutput(func(string) {})
	g.SetRetryConfig(time.Millisecond, 1)

	outcome, err := g.UpdateDependentModule(depDir, []gitmod.DepBump{{ModulePath: "github.com/test/mylib", NewVersion: "v0.0.1"}}, "feat: test")
	if err != nil {
		t.Fatalf("UpdateDependentModule: %v", err)
	}
	if outcome.Status != devflow.CascadeStatusDepsOnly || !strings.Contains(outcome.Reason, gitmod.ObjectionOtherReplaces) {
		t.Errorf("a replace of another module in tests/go.mod must make the dependent deps-only (%s), got %+v", gitmod.ObjectionOtherReplaces, outcome)
	}
	mod, _ := os.ReadFile(filepath.Join(depDir, "tests", "go.mod"))
	if !strings.Contains(string(mod), "replace github.com/test/other => ../../other") {
		t.Errorf("a replace of a module that was not published stays until that module is:\n%s", mod)
	}
}
