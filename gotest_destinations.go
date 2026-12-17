package devflow

import (
	"bytes"
	"context"
	"os"
	"strings"
)

const (
	edgeMainDir      = "web/edge"    // web/edge/main.go: the Worker main
	browserMainDir   = "web/browser" // web/browser/main.go: the browser main
	mainFile         = "main.go"
	browserPassLabel = "browser"
	workerPassLabel  = "worker"
	sitecPassLabel   = "sitec"
	sitecCommand     = "sitec" // the binary gotest runs; its own name, not the pass label
	sitecCheckArg    = "check" // sitec check: builds the page and edge scripts without writing
	sitecInstallPath = "webtyp.com/sitec/cmd/sitec@latest"
)

func buildTagsArg(runAll bool) string {
	if runAll {
		return "-tags=integration"
	}
	return ""
}

func isBrowserTestPackage(pkgPath string) bool {
	if hasElement(pkgPath, frontendFolder) {
		return true
	}
	return pkgPath == browserMainDir ||
		strings.HasSuffix(pkgPath, "/"+browserMainDir) ||
		strings.Contains(pkgPath, "/"+browserMainDir+"/")
}

func (g *Go) runBrowserTests(dir string, runAll bool, timeoutSec int) (output string, failed bool) {
	// Only browser-side packages (frontend/, web/browser) run in headless Chrome (D26, each folder on its
	// platform). Server tests and shared root packages already ran natively and may touch disk, env, or exec.
	allPkgs, listed := g.listWasmTestPackages(dir, runAll)
	var pkgs []string
	for _, p := range allPkgs {
		if isBrowserTestPackage(p) {
			pkgs = append(pkgs, p)
		}
	}
	if listed && len(pkgs) == 0 {
		return "", false
	}
	if len(pkgs) == 0 {
		pkgs = []string{"./..."}
	}
	args := []string{"test", "-exec", g.wasmExecArg(), "-count=1"}
	if tags := buildTagsArg(runAll); tags != "" {
		args = append(args, tags)
	}
	args = append(args, pkgs...)

	ctx, cancel := context.WithTimeout(context.Background(), g.wasmTimeout(timeoutSec))
	defer cancel()

	cmd := GoTestCmdFn(ctx, dir, "go", args...)
	cmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm")

	var out bytes.Buffer
	filter := NewConsoleFilter(g.consoleOutput)
	pipe := &paramWriter{
		write: func(p []byte) (n int, err error) {
			s := string(p)
			out.Write(p)
			filter.Add(s)
			return len(p), nil
		},
	}
	cmd.Stdout = pipe
	cmd.Stderr = pipe

	err := cmd.Run()
	failed = err != nil || ctx.Err() == context.DeadlineExceeded

	return out.String(), failed
}

func (g *Go) vetWebMain(pkgDir string) (output string, failed bool) {
	args := []string{"vet", "./" + pkgDir}

	cmd := GoTestCmdFn(context.Background(), g.rootDir, "go", args...)
	cmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm")

	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out

	err := cmd.Run()
	failed = err != nil

	return out.String(), failed
}

func (g *Go) runSitecCheck() (output string, failed bool) {
	cmd := GoTestCmdFn(context.Background(), g.rootDir, sitecCommand, sitecCheckArg)
	out, err := cmd.CombinedOutput()
	return string(out), err != nil
}
