package devflow_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"webtyp.com/command"
	"webtyp.com/devflow"
	gitmod "webtyp.com/git"
)

func hasArgs(want ...string) func([]string) bool {
	return func(a []string) bool {
		for _, w := range want {
			found := false
			for _, s := range a {
				if s == w {
					found = true
				}
			}
			if !found {
				return false
			}
		}
		return true
	}
}

func TestBrowserAndWorkerPasses(t *testing.T) {
	noBrowserTag := func(a []string) bool {
		for _, s := range a {
			if s == "-tags=browser" || s == "-tags=integration,browser" {
				return true
			}
		}
		return false
	}

	// D1: the browser tag no longer exists (BUILD_DESTINATIONS D24); no command passes it, even when a file names it.
	t.Run("D1: view.go with browser tag", func(t *testing.T) {
		dir, cleanup := testCreateGoModule("testd1")
		defer cleanup()

		os.WriteFile(filepath.Join(dir, "view.go"), []byte("//go:build browser\n\npackage main\n"), 0644)

		check := captureGoTest(t, dir, devflow.TestOptions{NoCache: true})
		if check(noBrowserTag) {
			t.Error("D1: found unexpected -tags=browser")
		}
	})

	// D4
	t.Run("D4: web/edge/main.go (no tag)", func(t *testing.T) {
		dir, cleanup := testCreateGoModule("testd4")
		defer cleanup()

		os.MkdirAll(filepath.Join(dir, "web", "edge"), 0755)
		os.WriteFile(filepath.Join(dir, "web", "edge", "main.go"), []byte("package main\n"), 0644)

		check := captureGoTest(t, dir, devflow.TestOptions{NoCache: true})
		if !check(hasArgs("vet", "./web/edge")) {
			t.Error("D4: missing expected args for vet ./web/edge")
		}
		if check(func(a []string) bool {
			return hasArgs("vet", "./web/edge")(a) && hasArgs("-tags=")(a)
		}) {
			t.Error("D4: found unexpected -tags= in vet run")
		}
	})

	// D5: the browser main is vetted and the tests run in headless Chrome, with no tag.
	t.Run("D5: web/browser/main.go (no tag)", func(t *testing.T) {
		dir, cleanup := testCreateGoModule("testd5")
		defer cleanup()

		os.MkdirAll(filepath.Join(dir, "web", "browser"), 0755)
		os.WriteFile(filepath.Join(dir, "web", "browser", "main.go"), []byte("package main\n"), 0644)
		os.WriteFile(filepath.Join(dir, "web", "browser", "main_test.go"), []byte("package main\n\nimport \"testing\"\n\nfunc TestOK(t *testing.T) {}\n"), 0644)

		check := captureGoTest(t, dir, devflow.TestOptions{NoCache: true})
		if !check(hasArgs("vet", "./web/browser")) {
			t.Error("D5: missing expected args for vet ./web/browser")
		}
		if !check(hasArgs("test", "-exec")) {
			t.Error("D5: missing the browser go test run")
		}
		if check(noBrowserTag) {
			t.Error("D5: found unexpected -tags=browser")
		}
	})

	// D6
	t.Run("D6: no web/edge/main.go", func(t *testing.T) {
		dir, cleanup := testCreateGoModule("testd6")
		defer cleanup()

		check := captureGoTest(t, dir, devflow.TestOptions{NoCache: true})
		if check(func(a []string) bool {
			return len(a) > 0 && a[0] == "vet" && hasArgs("./web/edge")(a)
		}) {
			t.Error("D6: found unexpected vet ./web/edge")
		}
	})

	// D9
	t.Run("D9: legacy web/edge.go and web/browser.go only", func(t *testing.T) {
		dir, cleanup := testCreateGoModule("testd9")
		defer cleanup()

		os.MkdirAll(filepath.Join(dir, "web"), 0755)
		os.WriteFile(filepath.Join(dir, "web", "edge.go"), []byte("//go:build wasm\n\npackage main\n"), 0644)
		os.WriteFile(filepath.Join(dir, "web", "browser.go"), []byte("package main\n"), 0644)

		check := captureGoTest(t, dir, devflow.TestOptions{NoCache: true})
		if check(func(a []string) bool {
			return len(a) > 0 && a[0] == "vet" && hasArgs("./web/edge")(a)
		}) {
			t.Error("D9: found unexpected vet ./web/edge")
		}
		if check(func(a []string) bool {
			return len(a) > 0 && a[0] == "vet" && hasArgs("./web/browser")(a)
		}) {
			t.Error("D9: found unexpected vet ./web/browser")
		}
	})
}

// A stories/ submodule (all !wasm: it drives Chrome) has nothing to run in the browser pass. Running go test there
// answered "no packages to test" and turned the whole browser pass red in every module that ships stories.
func TestBrowserPass_SkipsSubmoduleWithoutBrowserTests(t *testing.T) {
	dir, cleanup := testCreateGoModule("testbrowserstories")
	defer cleanup()
	os.MkdirAll(filepath.Join(dir, "web", "browser"), 0755)
	os.WriteFile(filepath.Join(dir, "web", "browser", "main.go"), []byte("package main\n"), 0644)
	os.WriteFile(filepath.Join(dir, "web", "browser", "main_test.go"), []byte("package main\n\nimport \"testing\"\n\nfunc TestOK(t *testing.T) {}\n"), 0644)
	stories := filepath.Join(dir, "stories")
	os.MkdirAll(stories, 0755)
	os.WriteFile(filepath.Join(stories, "go.mod"), []byte("module testbrowserstories/stories\n\ngo 1.20\n"), 0644)
	os.WriteFile(filepath.Join(stories, "story.go"), []byte("//go:build !wasm\n\npackage stories\n"), 0644)

	var browserRuns int
	check := captureGoTest(t, dir, devflow.TestOptions{NoCache: true})
	check(func(a []string) bool {
		if len(a) > 0 && a[0] == "test" && hasArgs("-exec")(a) {
			browserRuns++
		}
		return false
	})
	if browserRuns != 1 {
		t.Fatalf("browser go test runs = %d, want 1 (the root only; stories/ has no browser tests)", browserRuns)
	}
}

// A root module with web/browser/main.go and 0 wasm tests (even with a non-!wasm package) skips the browser
// test run instead of falling back to ./... and compiling server packages for wasm.
func TestBrowserPass_SkipsRootWithoutBrowserTests(t *testing.T) {
	dir, cleanup := testCreateGoModule("testbrowserrootnotests")
	defer cleanup()
	os.MkdirAll(filepath.Join(dir, "web", "browser"), 0755)
	os.WriteFile(filepath.Join(dir, "web", "browser", "main.go"), []byte("package main\n"), 0644)
	os.MkdirAll(filepath.Join(dir, "config"), 0755)
	os.WriteFile(filepath.Join(dir, "config", "app.go"), []byte("package config\n"), 0644)

	var browserRuns int
	check := captureGoTest(t, dir, devflow.TestOptions{NoCache: true})
	check(func(a []string) bool {
		if len(a) > 0 && a[0] == "test" && hasArgs("-exec")(a) {
			browserRuns++
		}
		return false
	})
	if browserRuns != 0 {
		t.Fatalf("browser go test runs = %d, want 0 (root has 0 wasm tests)", browserRuns)
	}
}

// Server tests in tests/ without a !wasm build tag already ran in the native pass and must not be
// executed in headless Chrome by the browser pass.
func TestBrowserPass_SkipsServerTestsWithoutWasmTag(t *testing.T) {
	dir, cleanup := testCreateGoModule("testbrowserservertests")
	defer cleanup()
	os.MkdirAll(filepath.Join(dir, "web", "browser"), 0755)
	os.WriteFile(filepath.Join(dir, "web", "browser", "main.go"), []byte("package main\n"), 0644)
	os.MkdirAll(filepath.Join(dir, "tests"), 0755)
	os.WriteFile(filepath.Join(dir, "tests", "server_test.go"), []byte("package tests\n\nimport \"testing\"\n\nfunc TestServer(t *testing.T) {}\n"), 0644)

	var browserRuns int
	check := captureGoTest(t, dir, devflow.TestOptions{NoCache: true})
	check(func(a []string) bool {
		if len(a) > 0 && a[0] == "test" && hasArgs("-exec")(a) {
			browserRuns++
		}
		return false
	})
	if browserRuns != 0 {
		t.Fatalf("browser go test runs = %d, want 0 (tests/ is not a browser-side package)", browserRuns)
	}
}

func TestSitecPass(t *testing.T) {
	run := func(t *testing.T, withBrowser bool, sitecCmd func() *exec.Cmd) (summary string, logs string, sitecCalls int) {
		t.Helper()
		dir, cleanup := testCreateGoModule("testsitecpass")
		defer cleanup()
		if withBrowser {
			os.MkdirAll(filepath.Join(dir, "web", "browser"), 0755)
			os.WriteFile(filepath.Join(dir, "web", "browser", "main.go"), []byte("package main\n"), 0644)
		}

		git, _ := gitmod.NewGit()
		g, _ := devflow.NewGo(git)
		g.SetRootDir(dir)
		var logBuf strings.Builder
		g.SetConsoleOutput(func(s string) {
			logBuf.WriteString(s)
			logBuf.WriteByte('\n')
		})

		origCmd, origExec := devflow.GoTestCmdFn, command.Exec
		t.Cleanup(func() { devflow.GoTestCmdFn, command.Exec = origCmd, origExec })

		devflow.GoTestCmdFn = func(ctx context.Context, d, name string, args ...string) *exec.Cmd {
			if name == "sitec" && len(args) > 0 && args[0] == "check" {
				sitecCalls++
				return sitecCmd()
			}
			return exec.Command("true")
		}
		command.Exec = func(name string, args ...string) *exec.Cmd {
			if name == "go" || (name == "which" && len(args) > 0 && (args[0] == "sitec" || args[0] == "wasmbrowsertest")) {
				return exec.Command("true")
			}
			return origExec(name, args...)
		}

		summary, _ = g.Test(devflow.TestOptions{NoCache: true})
		return summary, logBuf.String(), sitecCalls
	}

	t.Run("browser main + failing sitec check", func(t *testing.T) {
		summary, logs, calls := run(t, true, func() *exec.Cmd {
			return exec.Command("sh", "-c", "echo 'sitec: build-time code reached a shipped module' >&2; exit 1")
		})
		if calls != 1 {
			t.Fatalf("sitec calls = %d, want 1", calls)
		}
		if !strings.Contains(summary, "sitec ❌") {
			t.Errorf("summary = %q, want sitec ❌", summary)
		}
		if !strings.Contains(logs, "build-time code reached a shipped module") {
			t.Errorf("logs = %q, want sitec failure output", logs)
		}
	})

	t.Run("browser main + passing sitec check", func(t *testing.T) {
		summary, _, calls := run(t, true, func() *exec.Cmd {
			return exec.Command("true")
		})
		if calls != 1 {
			t.Fatalf("sitec calls = %d, want 1", calls)
		}
		if !strings.Contains(summary, "sitec ✅") {
			t.Errorf("summary = %q, want sitec ✅", summary)
		}
	})

	t.Run("no web/browser or web/edge", func(t *testing.T) {
		summary, _, calls := run(t, false, func() *exec.Cmd {
			return exec.Command("true")
		})
		if calls != 0 {
			t.Fatalf("sitec calls = %d, want 0", calls)
		}
		if strings.Contains(summary, "sitec") {
			t.Errorf("summary = %q, did not expect sitec pass", summary)
		}
	})
}
