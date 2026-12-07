package devflow_test

import (
	"os"
	"path/filepath"
	"testing"
	"webtyp.com/devflow"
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
