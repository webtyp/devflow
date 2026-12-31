package devflow

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// The sides of a repo (BUILD_DESTINATIONS D25, D34): the root is shared, frontend/ is browser code, backend/ server and
// edge code, buildassets/ code that only runs while sitec builds (asset producers; a whole build-time library imports the
// marker webtyp.com/buildassets instead, and sitec refuses a shipped module that reaches it); the imports of each main
// decide what enters its binary. The page and the edge are JavaScript (goesm), only
// Web Workers are WebAssembly, so the one place a wasm tag belongs is a Web Worker's main.go, where it picks the compiler.
const (
	frontendFolder    = "frontend"
	browserConfigFile = "config/browser.go"
	browserDemoFile   = "seed/demo.go" // a module's demo plays the app (view.Demo): it assembles the page too
	backendFolder     = "backend"
	buildAssetsFolder = "buildassets"
	buildAssetsMarker = "webtyp.com/buildassets" // a whole build-time library imports it once (css, widget/style)
	sidesLabel        = "sides"
	workerFolder      = "webworker"  // a library's Web Worker: <lib>/webworker/main.go
	workersFolder     = "webworkers" // an app's Web Workers: web/webworkers/<name>/main.go

	// sidesAreErrors turns the sides report from a warning into a failure (D29): it flips when every repo of the
	// ecosystem reports nothing.
	sidesAreErrors = true

	sideRootImportsFrontend = "%s: the shared root imports %s; the root never imports a frontend/ or backend/ package"
	sideFrontendImportsBack = "%s: frontend code imports %s; backend code never reaches the browser"
	sideImportsBuildAssets  = "%s: imports %s, build-time code; only a buildassets/ folder or a library that imports webtyp.com/buildassets may import it"
	sideWasmTag             = "%s: //go:build %s; a wasm tag belongs only on a Web Worker's main.go: browser code goes to frontend/, server code to backend/, and what differs by platform is passed in by the main (BUILD_DESTINATIONS D34)"
	sideBrowserTag          = "%s: //go:build %s; the browser tag no longer exists and no tool passes it (BUILD_DESTINATIONS D24): drop it, and a test that needs syscall/js moves to a frontend/ folder"
	browserTag              = "browser"
	sideWasmSuffix          = "%s: *_wasm.go / *_js.go belongs only in webtyp/js or webtyp/dom; put browser code in the root over webtyp/js"
	sideTestWasmTag         = "%s: //go:build %s in a test; a test that needs a page moves to tests/browser/ and runs with apptest.RunStaticSite (GOPUSH_GATES D1)"
	sideUntaggedPageTest    = "%s: a test uses the js bridge (Global, ValueOf, Value…) outside frontend/ and tests/browser/; natively it runs against stubs and passes without a page. Move it to tests/browser/ (apptest.RunStaticSite) (GOPUSH_GATES D1)"
	sideFrontendAlone       = "frontend/: a browser-only package keeps frontend/ without backend/; it merges into the root with the next change to this repo (GOPUSH_GATES D4)"
	sideComponentsNoSides   = "%s: components has no frontend/ or backend/ folder (only buildassets/)"
	sideRootImportsAnyFront = "%s: the shared root imports %s (a frontend/ package); use a root package over webtyp/js"
)

// SidesReport lists what breaks the three places of a repo, one verbatim line per problem, sorted. HasBrowserTag is
// set when one of them is a file tagged browser, which fails gotest at once.
type SidesReport struct {
	Problems      []string
	HasBrowserTag bool
	// TestTagNotices are the test files that still carry a wasm tag (GOPUSH_GATES D1): never a failure, a count
	// (`sides ⚠️ N`) that the next change to that repo clears by moving them to tests/browser/.
	TestTagNotices []string
}

// CheckSides reads every non-test Go file of the module at rootDir (nested modules, tests/, testdata/ and folders
// starting with _ or . are skipped) and reports the root importing frontend/ or backend/, frontend/ importing a
// backend package, and a build constraint naming wasm anywhere but a Web Worker's main.go. A file tagged browser is
// reported wherever it is, tests included.
//
//	r, err := devflow.CheckSides("."); for _, p := range r.Problems { fmt.Println(p) }
func CheckSides(rootDir string) (SidesReport, error) {
	var report SidesReport
	fset := token.NewFileSet()
	browserBase := isBrowserBaseModule(moduleNameOf(rootDir))
	buildAssetsLibs := markedBuildAssetsDirs(rootDir, fset)
	err := filepath.WalkDir(rootDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == rootDir {
				return nil
			}
			name := d.Name()
			if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "vendor" || name == "testdata" || name == "tests" || name == "node_modules" {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir // a nested module checks itself
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(rootDir, path)
		rel = filepath.ToSlash(rel)
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly|parser.ParseComments)
		if err != nil {
			return nil // vet reports syntax errors
		}
		if c := buildConstraint(f.Comments, f.Package); namesTag(c, browserTag) {
			report.Problems = append(report.Problems, fmt.Sprintf(sideBrowserTag, rel, c))
			report.HasBrowserTag = true
		}
		side := sideOf(filepath.ToSlash(filepath.Dir(rel)))
		if rel == browserConfigFile || rel == browserDemoFile {
			side = frontendFolder // the app's browser composition, like web/browser (GOPUSH_GATES D9)
		}
		if mod := moduleNameOf(rootDir); mod == "webtyp.com/components" && (side == frontendFolder || side == backendFolder) {
			report.Problems = append(report.Problems, fmt.Sprintf(sideComponentsNoSides, rel))
		}
		if buildConstraint(f.Comments, f.Package) == "" && !browserBase && !isWorkerMain(rel) && (strings.HasSuffix(rel, "_wasm.go") || strings.HasSuffix(rel, "_js.go")) {
			report.Problems = append(report.Problems, fmt.Sprintf(sideWasmSuffix, rel))
		}
		if c := buildConstraint(f.Comments, f.Package); c != "" && namesWasm(c) && !namesProcessor(c) && !isWorkerMain(rel) && !browserBase {
			report.Problems = append(report.Problems, fmt.Sprintf(sideWasmTag, rel, c))
		}
		buildAssetsCode := hasElement(filepath.ToSlash(filepath.Dir(rel)), buildAssetsFolder) || buildAssetsLibs[filepath.Dir(path)]
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			switch {
			case !buildAssetsCode && hasElement(p, buildAssetsFolder) && p != buildAssetsMarker:
				report.Problems = append(report.Problems, fmt.Sprintf(sideImportsBuildAssets, rel, p))
			case side == "" && isLocalSide(rootDir, p):
				report.Problems = append(report.Problems, fmt.Sprintf(sideRootImportsFrontend, rel, p))
			case side == "" && hasElement(p, frontendFolder):
				report.Problems = append(report.Problems, fmt.Sprintf(sideRootImportsAnyFront, rel, p))
			case side == frontendFolder && hasElement(p, backendFolder):
				report.Problems = append(report.Problems, fmt.Sprintf(sideFrontendImportsBack, rel, p))
			}
		}
		return nil
	})
	if err == nil {
		err = reportBrowserTaggedTests(rootDir, fset, &report, browserBase)
	}
	if hasDir(filepath.Join(rootDir, "frontend")) && !hasDir(filepath.Join(rootDir, "backend")) && !hasDir(filepath.Join(rootDir, "web")) && !shipsWebWorker(rootDir) {
		report.TestTagNotices = append(report.TestTagNotices, sideFrontendAlone)
	}
	sort.Strings(report.Problems)
	sort.Strings(report.TestTagNotices)
	return report, err
}

// reportBrowserTaggedTests adds the test files tagged browser (the walk above skips tests): tests/ and every _test.go.
func reportBrowserTaggedTests(rootDir string, fset *token.FileSet, report *SidesReport, browserBase bool) error {
	return filepath.WalkDir(rootDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != rootDir && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "vendor" || name == "testdata" || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return nil
		}
		if rel, _ := filepath.Rel(rootDir, path); untaggedPageTest(filepath.ToSlash(rel), f, browserBase) {
			report.Problems = append(report.Problems, fmt.Sprintf(sideUntaggedPageTest, filepath.ToSlash(rel)))
		}
		if c := buildConstraint(f.Comments, f.Package); namesTag(c, browserTag) {
			rel, _ := filepath.Rel(rootDir, path)
			report.Problems = append(report.Problems, fmt.Sprintf(sideBrowserTag, filepath.ToSlash(rel), c))
			report.HasBrowserTag = true
		}
		if c := buildConstraint(f.Comments, f.Package); c != "" && namesWasm(c) && !browserBase {
			rel, _ := filepath.Rel(rootDir, path)
			rel = filepath.ToSlash(rel)
			if !isWorkerMain(rel) {
				report.TestTagNotices = append(report.TestTagNotices, fmt.Sprintf(sideTestWasmTag, rel, c))
			}
		}
		return nil
	})
}

// untaggedPageTest: a test that imports the js bridge but is neither tagged nor in a place that runs in a page
// (frontend/, web/browser/, tests/browser/) — it would run natively against the stubs of webtyp/js (every value
// undefined) and pass green without ever touching a page (GOPUSH_GATES D1). A bridge module (js, dom, time) tests its own stubs.
func untaggedPageTest(rel string, f *ast.File, browserBase bool) bool {
	if browserBase || buildConstraint(f.Comments, f.Package) != "" || strings.HasSuffix(rel, "_wasm_test.go") || strings.HasSuffix(rel, "_js_test.go") {
		return false
	}
	dir := filepath.ToSlash(filepath.Dir(rel))
	if hasElement(dir, frontendFolder) || dir == "web/browser" || strings.HasPrefix(dir, "web/browser/") || dir == "tests/browser" || strings.HasPrefix(dir, "tests/browser/") {
		return false
	}
	name := ""
	for _, imp := range f.Imports {
		if p := strings.Trim(imp.Path.Value, `"`); p == "webtyp.com/js" || p == "syscall/js" {
			name = "js"
			if imp.Name != nil {
				name = imp.Name.Name
			}
		}
	}
	if name == "" {
		return false
	}
	stubbed := false
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == name && jsStubbed[sel.Sel.Name] {
				stubbed = true
			}
		}
		return !stubbed
	})
	return stubbed
}

// jsStubbed: what webtyp/js answers with an empty value outside a browser (js/value_nowasm.go). Constants and
// plain types (js.Runtime, js.Message) work natively and are fine in any test.
var jsStubbed = map[string]bool{"Global": true, "Null": true, "Undefined": true, "ValueOf": true, "FuncOf": true, "Value": true, "Func": true, "CopyBytesToGo": true, "CopyBytesToJS": true}

// markedBuildAssetsDirs: the directories whose package imports webtyp.com/buildassets in a non-test file — a whole
// build-time library, which may import other build-time code.
func markedBuildAssetsDirs(rootDir string, fset *token.FileSet) map[string]bool {
	dirs := map[string]bool{}
	_ = filepath.WalkDir(rootDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return nil
		}
		for _, imp := range f.Imports {
			if strings.Trim(imp.Path.Value, `"`) == buildAssetsMarker {
				dirs[filepath.Dir(path)] = true
			}
		}
		return nil
	})
	return dirs
}

// sideOf answers backend, frontend or "" (shared) for a directory relative to the module root.
func sideOf(relDir string) string {
	// the server and edge mains and the migration binary are server code: they import backend/ (project-layout)
	if relDir == "migrate" || strings.HasPrefix(relDir, "migrate/") ||
		relDir == "web/server" || strings.HasPrefix(relDir, "web/server/") ||
		relDir == "web/edge" || strings.HasPrefix(relDir, "web/edge/") {
		return backendFolder
	}
	// the page's main is browser composition: it imports frontend/ (appkit/frontend, devtools/frontend) and never a backend
	if relDir == "web/browser" || strings.HasPrefix(relDir, "web/browser/") {
		return frontendFolder
	}
	if hasElement(relDir, backendFolder) {
		return backendFolder
	}
	if hasElement(relDir, frontendFolder) {
		return frontendFolder
	}
	return ""
}

func hasElement(path, element string) bool {
	for _, el := range strings.Split(path, "/") {
		if el == element {
			return true
		}
	}
	return false
}

// isLocalSide: an import of this module's own frontend/ or backend/ packages.
func isLocalSide(rootDir, importPath string) bool {
	mod := moduleNameOf(rootDir)
	if mod == "" || (importPath != mod && !strings.HasPrefix(importPath, mod+"/")) {
		return false
	}
	return sideOf(strings.TrimPrefix(importPath, mod)) != ""
}

func moduleNameOf(rootDir string) string {
	data, err := os.ReadFile(filepath.Join(rootDir, "go.mod"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			return strings.Trim(strings.TrimSpace(rest), `"`)
		}
	}
	return ""
}

// buildConstraint returns the expression of the file's //go:build line, "" when it has none.
func buildConstraint(comments []*ast.CommentGroup, pkgPos token.Pos) string {
	for _, g := range comments {
		if g.Pos() >= pkgPos {
			break
		}
		for _, c := range g.List {
			if rest, ok := strings.CutPrefix(c.Text, "//go:build "); ok {
				return strings.TrimSpace(rest)
			}
		}
	}
	return ""
}

// isWorkerMain: the main.go of a webworker/ folder (a library's, or web/webworkers/<name>/ of an app): the one file
// whose wasm tag is right, because it picks the compiler sitec uses (sitec.WorkerRuntime).
func isWorkerMain(rel string) bool {
	if filepath.Base(rel) != "main.go" {
		return false
	}
	dir := filepath.ToSlash(filepath.Dir(rel))
	return filepath.Base(dir) == workerFolder || filepath.Base(filepath.Dir(dir)) == workersFolder
}

// isBrowserBaseModule: the platform bridges (GOPUSH_GATES D2/D3): the only libraries whose files may carry a wasm tag,
// because they are the ones that pick the host's implementation (the DOM, the JS bridge, the clock) and the whole
// ecosystem imports them under one name.
func isBrowserBaseModule(mod string) bool {
	return mod == "webtyp.com/dom" || mod == "webtyp.com/js" || mod == "webtyp.com/time" ||
		mod == "webtyp.com/crypto" || mod == "webtyp.com/fetch" || mod == "webtyp.com/lang"
}

func namesWasm(expr string) bool { return namesTag(expr, "wasm") }

// namesProcessor: the build expression lists real CPUs too, so wasm is there as one more processor (byte order,
// word size) and not as the browser side of the program.
func namesProcessor(expr string) bool {
	for _, arch := range []string{"386", "amd64", "arm", "arm64", "riscv64", "loong64"} {
		if namesTag(expr, arch) {
			return true
		}
	}
	return false
}

// namesTag: the build expression mentions tag, negated or not.
func namesTag(expr, tag string) bool {
	for _, tok := range strings.FieldsFunc(expr, func(r rune) bool { return strings.ContainsRune(" !&|()", r) }) {
		if tok == tag {
			return true
		}
	}
	return false
}

// nativePackages is what the native passes (vet, style, tests, coverage) build: "./..." when the module has no
// frontend/ package, otherwise every package of the module except those under a frontend/ folder, which only build
// for js/wasm and are checked by the browser pass. frontendPkgs are those left out.
func nativePackages(dir string, runAll bool) (native, frontendPkgs []string) {
	args := []string{"list", "-e", "-f", "{{.ImportPath}}"}
	if runAll {
		args = append(args, "-tags=integration")
	}
	args = append(args, "./...")
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return []string{"./..."}, nil
	}
	var all []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		if hasElement(line, frontendFolder) {
			frontendPkgs = append(frontendPkgs, line)
			continue
		}
		all = append(all, line)
	}
	if len(frontendPkgs) == 0 {
		return []string{"./..."}, nil
	}
	return all, frontendPkgs // all is empty when the module is only frontend code: the native passes then build nothing
}
