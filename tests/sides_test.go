package devflow_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"webtyp.com/devflow"
)

// writeModule writes files (path → source) under a new module example.com/lib.
func writeModule(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files["go.mod"] = "module example.com/lib\n\ngo 1.26\n"
	for name, src := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestSides_ThreePlacesReportNothing(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"lib.go":                    "package lib\n\nfunc Name() string { return \"a\" }\n",
		"frontend/screen.go":        "package frontend\n\nimport \"example.com/lib\"\n\nvar _ = lib.Name\n",
		"backend/store.go":          "package backend\n\nimport \"example.com/lib\"\n\nvar _ = lib.Name\n",
		"glyph/buildassets/svg.go":  "package buildassets\n\nfunc Def() {}\n",
		"widget/buildassets/css.go": "package buildassets\n\nimport _ \"example.com/lib/glyph/buildassets\"\n",
		// a whole build-time library: it imports the marker, so it may import build-time code
		"style/style.go":     "package style\n\nimport (\n\t_ \"webtyp.com/buildassets\"\n\t_ \"example.com/lib/glyph/buildassets\"\n)\n",
		"tests/lib_wasm.go":  "//go:build wasm\n\npackage tests\n",
		"frontend/x_test.go": "//go:build wasm\n\npackage frontend\n",
		// the one place a wasm tag belongs: a Web Worker's main picks its compiler (sitec.WorkerRuntime)
		"webworker/main.go":            "//go:build wasm && tinygo\n\npackage main\n",
		"web/webworkers/model/main.go": "//go:build wasm && !tinygo\n\npackage main\n",
		"web/browser/main.go":          "package main\n\nimport _ \"example.com/lib/frontend\"\n", // the page's main picks browser code
		"web/server/main.go":           "package main\n\nimport _ \"example.com/lib/backend\"\n",
		"web/edge/main.go":             "package main\n\nimport _ \"example.com/lib/backend\"\n",
		"migrate/main.go":              "package main\n\nimport _ \"example.com/lib/backend\"\n",
		"migrate/pastdb/plan.go":       "package pastdb\n\nimport _ \"example.com/lib/backend\"\n",
	})

	report, err := devflow.CheckSides(dir)

	if err != nil || len(report.Problems) != 0 {
		t.Fatalf("err %v, problems %v; want none", err, report.Problems)
	}
}

func TestSides_ReportsEachBrokenRule(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"lib.go":                   "package lib\n\nimport _ \"example.com/lib/backend\"\n",
		"lib_wasm.go":              "//go:build wasm\n\npackage lib\n",
		"css.go":                   "//go:build !wasm\n\npackage lib\n",
		"frontend/screen.go":       "package frontend\n\nimport _ \"webtyp.com/appkit/backend\"\n",
		"backend/disk.go":          "//go:build !wasm\n\npackage backend\n",
		"glyph/buildassets/svg.go": "package buildassets\n",
		"frontend/icon.go":         "package frontend\n\nimport _ \"example.com/lib/glyph/buildassets\"\n",
	})

	report, err := devflow.CheckSides(dir)

	const why = "; a wasm tag belongs only on a Web Worker's main.go: browser code goes to frontend/, server code to backend/, and what differs by platform is passed in by the main (BUILD_DESTINATIONS D34)"
	want := []string{
		"backend/disk.go: //go:build !wasm" + why,
		"css.go: //go:build !wasm" + why,
		"frontend/icon.go: imports example.com/lib/glyph/buildassets, build-time code; only a buildassets/ folder or a library that imports webtyp.com/buildassets may import it",
		"frontend/screen.go: frontend code imports webtyp.com/appkit/backend; backend code never reaches the browser",
		"lib.go: the shared root imports example.com/lib/backend; the root never imports a frontend/ or backend/ package",
		"lib_wasm.go: //go:build wasm" + why,
	}
	if err != nil || !reflect.DeepEqual(report.Problems, want) {
		t.Fatalf("err %v\ngot  %q\nwant %q", err, report.Problems, want)
	}
}

// The browser tag no longer exists (BUILD_DESTINATIONS D24): a file that names it, a test included, fails gotest.
func TestSides_BrowserTagFails(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"lib.go":           "package lib\n",
		"view.go":          "//go:build browser\n\npackage lib\n",
		"tests/ui_test.go": "//go:build !browser\n\npackage tests\n",
	})

	report, err := devflow.CheckSides(dir)

	const why = "; the browser tag no longer exists and no tool passes it (BUILD_DESTINATIONS D24): drop it, and a test that needs syscall/js moves to a frontend/ folder"
	want := []string{
		"tests/ui_test.go: //go:build !browser" + why,
		"view.go: //go:build browser" + why,
	}
	if err != nil || !report.HasBrowserTag || !reflect.DeepEqual(report.Problems, want) {
		t.Fatalf("err %v, browser tag %v\ngot  %q\nwant %q", err, report.HasBrowserTag, report.Problems, want)
	}
}

// A wasm tag in a test is a notice (`sides ⚠️ N`), never a failure: the next change to that repo moves the test to tests/browser/.
func TestSides_WasmTagInATestIsANotice(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"lib.go":           "package lib\n",
		"view_test.go":     "//go:build wasm\n\npackage lib\n",
		"plain_test.go":    "package lib\n",
		"tests/ui_test.go": "//go:build !wasm\n\npackage tests\n",
	})

	report, err := devflow.CheckSides(dir)

	const why = " in a test; a test that needs a page moves to tests/browser/ and runs with apptest.RunStaticSite (GOPUSH_GATES D1)"
	want := []string{
		"tests/ui_test.go: //go:build !wasm" + why,
		"view_test.go: //go:build wasm" + why,
	}
	if err != nil || len(report.Problems) != 0 || !reflect.DeepEqual(report.TestTagNotices, want) {
		t.Fatalf("err %v, problems %q\ngot  %q\nwant %q", err, report.Problems, report.TestTagNotices, want)
	}
}

// The platform bridges (js, dom, time) keep their wasm-tagged tests: they are where the host's implementation is picked.
func TestSides_PlatformBridgeKeepsItsWasmTests(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":        "module webtyp.com/time\n\ngo 1.26\n",
		"clock.go":      "package time\n",
		"clock_js.go":   "//go:build wasm\n\npackage time\n",
		"clock_test.go": "//go:build wasm\n\npackage time\n",
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	report, err := devflow.CheckSides(dir)

	if err != nil || len(report.Problems) != 0 || len(report.TestTagNotices) != 0 {
		t.Fatalf("err %v, problems %q, notices %q; want none", err, report.Problems, report.TestTagNotices)
	}
}

// The page's main may import frontend/ but never backend/: the folder under web/ says which binary it builds.
func TestSides_PageMainImportsFrontendNotBackend(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"lib.go":              "package lib\n",
		"frontend/screen.go":  "package frontend\n",
		"backend/store.go":    "package backend\n",
		"web/browser/main.go": "package main\n\nimport (\n\t_ \"example.com/lib/backend\"\n\t_ \"example.com/lib/frontend\"\n)\n",
	})

	report, err := devflow.CheckSides(dir)

	want := []string{"web/browser/main.go: frontend code imports example.com/lib/backend; backend code never reaches the browser"}
	if err != nil || !reflect.DeepEqual(report.Problems, want) {
		t.Fatalf("err %v\ngot  %q\nwant %q", err, report.Problems, want)
	}
}

// config/browser.go is the app's browser composition (like web/browser): it may import any frontend/; other root files may not.
func TestSides_BrowserConfigMayImportFrontendTheRestOfTheRootMayNot(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"lib.go":             "package lib\n",
		"frontend/screen.go": "package frontend\n",
		"seed/demo.go":       "package seed\n\nimport _ \"example.com/lib/frontend\"\n",
		"config/browser.go":  "package config\n\nimport _ \"example.com/lib/frontend\"\n",
		"seed/other.go":      "package seed\n\nimport _ \"example.com/lib/frontend\"\n",
	})

	report, err := devflow.CheckSides(dir)

	if err != nil || len(report.Problems) != 1 || !strings.HasPrefix(report.Problems[0], "seed/other.go:") {
		t.Fatalf("err %v, problems %q; want only seed/other.go", err, report.Problems)
	}
}

// A test that calls the js bridge outside frontend/ and tests/browser/ runs against the native stubs (every value
// undefined) and would pass green without a page: it is refused (GOPUSH_GATES D1). Types and constants are fine.
func TestSides_UntaggedTestUsingTheJSBridgeNeedsAPage(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"lib.go":                     "package lib\n",
		"lib_test.go":                "package lib\n\nimport (\n\t\"testing\"\n\n\t\"webtyp.com/js\"\n)\n\nfunc TestX(t *testing.T) { _ = js.Global() }\n",
		"constants_test.go":          "package lib\n\nimport (\n\t\"testing\"\n\n\t\"webtyp.com/js\"\n)\n\nfunc TestY(t *testing.T) { _ = js.RuntimeTinyGo }\n",
		"frontend/screen_test.go":    "package frontend\n\nimport (\n\t\"testing\"\n\n\t\"webtyp.com/js\"\n)\n\nfunc TestZ(t *testing.T) { _ = js.Global() }\n",
		"tests/browser/page_test.go": "package browser\n\nimport (\n\t\"testing\"\n\n\t\"webtyp.com/js\"\n)\n\nfunc TestW(t *testing.T) { _ = js.Global() }\n",
	})

	report, err := devflow.CheckSides(dir)

	if err != nil || len(report.Problems) != 1 || !strings.HasPrefix(report.Problems[0], "lib_test.go:") {
		t.Fatalf("err %v, problems %q; want only lib_test.go", err, report.Problems)
	}
}

// A file chosen by byte order lists wasm among other processors: that is not a browser side.
func TestSides_ProcessorListNamingWasmIsNotASide(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"codec_le.go": "//go:build 386 || amd64 || arm64 || wasm\n\npackage lib\n",
		"codec_be.go": "//go:build !(386 || amd64 || arm64 || wasm)\n\npackage lib\n",
	})
	report, err := devflow.CheckSides(dir)
	if err != nil || len(report.Problems) != 0 {
		t.Fatalf("err %v, problems %q", err, report.Problems)
	}
}
