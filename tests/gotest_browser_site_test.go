package devflow_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"webtyp.com/devflow"
	gitmod "webtyp.com/git"
)

// A library with tests/browser/go.mod gets one more pass, run inside that module: its own go.mod carries apptest.
func TestGotestBrowserSite_RunsTheModuleOfTestsBrowser(t *testing.T) {
	dir := t.TempDir()
	for name, src := range map[string]string{
		"go.mod":                     "module example.com/lib\n\ngo 1.24\n",
		"lib.go":                     "package lib\n",
		"tests/browser/go.mod":       "module example.com/lib/tests/browser\n\ngo 1.24\n",
		"tests/browser/page_test.go": "package browser_test\n",
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git, _ := gitmod.NewGit()
	g, err := devflow.NewGo(git)
	if err != nil {
		t.Fatal(err)
	}
	g.SetRootDir(dir)

	var inBrowserModule bool
	orig := devflow.GoTestCmdFn
	t.Cleanup(func() { devflow.GoTestCmdFn = orig })
	devflow.GoTestCmdFn = func(ctx context.Context, runDir string, name string, args ...string) *exec.Cmd {
		if strings.HasSuffix(filepath.ToSlash(runDir), "tests/browser") && strings.Contains(strings.Join(args, " "), "./...") {
			inBrowserModule = true
		}
		return exec.Command("true")
	}

	out, err := g.Test(devflow.TestOptions{NoCache: true})

	if err != nil || !inBrowserModule || !strings.Contains(out, "browser tests ✅") {
		t.Fatalf("err %v, ran in tests/browser %v, out %q; want the pass to run and report «browser tests ✅»", err, inBrowserModule, out)
	}
}

// A library that ships webworker/main.go and has no tests/browser/ does not pass the gate: a Worker is proved in a page.
func TestGotestBrowserSite_AWebWorkerWithoutPageTestsFails(t *testing.T) {
	dir := t.TempDir()
	for name, src := range map[string]string{
		"go.mod":            "module example.com/lib\n\ngo 1.24\n",
		"lib.go":            "package lib\n",
		"webworker/main.go": "package main\n\nfunc main() {}\n",
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git, _ := gitmod.NewGit()
	g, err := devflow.NewGo(git)
	if err != nil {
		t.Fatal(err)
	}
	g.SetRootDir(dir)
	orig := devflow.GoTestCmdFn
	t.Cleanup(func() { devflow.GoTestCmdFn = orig })
	devflow.GoTestCmdFn = func(ctx context.Context, runDir string, name string, args ...string) *exec.Cmd {
		return exec.Command("true")
	}

	out, _ := g.Test(devflow.TestOptions{NoCache: true})

	if !strings.Contains(out, "browser tests ❌") {
		t.Fatalf("out %q; want «browser tests ❌» for a Web Worker without tests/browser/", out)
	}
}

// frontend/ without backend/ in a browser-only package is a «sides ⚠️» notice (it merges into the root with the next change), but a library that ships a Web Worker keeps it:
// its root is the heavy half and frontend/ is the page's client of the Worker (pdf, GOPUSH_GATES D4).
func TestGotestSides_FrontendWithoutBackendIsANoticeUnlessAWebWorkerLibrary(t *testing.T) {
	run := func(files map[string]string) string {
		dir := t.TempDir()
		for name, src := range files {
			p := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		git, _ := gitmod.NewGit()
		g, err := devflow.NewGo(git)
		if err != nil {
			t.Fatal(err)
		}
		g.SetRootDir(dir)
		orig := devflow.GoTestCmdFn
		t.Cleanup(func() { devflow.GoTestCmdFn = orig })
		devflow.GoTestCmdFn = func(ctx context.Context, runDir string, name string, args ...string) *exec.Cmd {
			return exec.Command("true")
		}
		out, _ := g.Test(devflow.TestOptions{NoCache: true})
		return out
	}
	base := map[string]string{"go.mod": "module example.com/lib\n\ngo 1.24\n", "lib.go": "package lib\n", "frontend/client.go": "package frontend\n"}
	if out := run(base); !strings.Contains(out, "sides ⚠️") {
		t.Fatalf("out %q; want a sides notice without a Worker", out)
	}
	withWorker := map[string]string{"webworker/main.go": "package main\n\nfunc main() {}\n"}
	for k, v := range base {
		withWorker[k] = v
	}
	if out := run(withWorker); strings.Contains(out, "sides ⚠️") {
		t.Fatalf("out %q; a library with webworker/main.go keeps frontend/", out)
	}
}
