package devflow

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/analysis"
)

var syscallJSAnalyzer = &analysis.Analyzer{
	Name: "syscalljs",
	Doc:  "forbids direct import of syscall/js outside webtyp.com/js",
	Run:  runSyscallJS,
}

func runSyscallJS(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() == "webtyp.com/js" {
		return nil, nil
	}
	for _, f := range pass.Files {
		for _, imp := range f.Imports {
			if imp.Path.Value == `"syscall/js"` {
				pass.Reportf(imp.Pos(), `direct import of "syscall/js" is forbidden; use "webtyp.com/js"`)
			}
		}
	}
	return nil, nil
}

// checkBrowserLayoutAndSyscallJS checks for:
// 1. A frontend/ directory without backend/ (browser-only drivers must live in the root) — unless the root ships a Web
// Worker (webworker/main.go): its root is the heavy half that must not enter the page, so frontend/ is the page's client of it.
// 2. Direct imports of "syscall/js" outside webtyp.com/js (including wasm-only files).
func checkBrowserLayoutAndSyscallJS(rootDir string) string {
	var issues []string

	if hasDir(filepath.Join(rootDir, "frontend")) && !hasDir(filepath.Join(rootDir, "backend")) && !hasDir(filepath.Join(rootDir, "web")) && !shipsWebWorker(rootDir) {
		issues = append(issues, "frontend/ directory without backend/ is forbidden in browser-only packages; move code to the root")
	}

	if !isModule(rootDir, "webtyp.com/js") {
		fset := token.NewFileSet()
		_ = filepath.WalkDir(rootDir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				name := d.Name()
				if name == ".git" || name == "vendor" || name == "testdata" || name == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") {
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				return nil
			}
			for _, imp := range f.Imports {
				if imp.Path.Value == `"syscall/js"` {
					rel, _ := filepath.Rel(rootDir, path)
					pos := fset.Position(imp.Pos())
					issues = append(issues, fmt.Sprintf(`%s:%d: direct import of "syscall/js" is forbidden; use "webtyp.com/js"`, rel, pos.Line))
				}
			}
			return nil
		})
	}

	return strings.Join(issues, "\n")
}

func hasDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func isModule(rootDir, modPath string) bool {
	data, err := os.ReadFile(filepath.Join(rootDir, "go.mod"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "module" && fields[1] == modPath {
			return true
		}
	}
	return false
}
