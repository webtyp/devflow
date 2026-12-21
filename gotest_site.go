package devflow

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	siteTestsPassLabel = "browser tests"
	siteTestsFolder    = "tests/browser" // GOPUSH_GATES D1: a module of its own, so its go.mod carries apptest and the library's never does
	siteTestsMinTime   = 180
)

// hasBrowserSiteTests reports whether rootDir has the tests/browser/ module that tests a page in Chrome.
func hasBrowserSiteTests(rootDir string) bool {
	_, err := os.Stat(filepath.Join(rootDir, filepath.FromSlash(siteTestsFolder), "go.mod"))
	return err == nil
}

// runBrowserSiteTests runs `go test ./...` inside tests/browser/, whose tests build a page and drive Chrome with
// apptest.RunStaticSite. It returns the output and whether it failed.
func (g *Go) runBrowserSiteTests(timeoutSec int) (string, bool) {
	tSec := timeoutSec * 4
	if tSec < siteTestsMinTime {
		tSec = siteTestsMinTime
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(tSec+30)*time.Second)
	defer cancel()

	dir := filepath.Join(g.rootDir, filepath.FromSlash(siteTestsFolder))
	args := []string{"test", "-v", "-count=1", fmt.Sprintf("-timeout=%ds", tSec), "./..."}
	cmd := GoTestCmdFn(ctx, dir, "go", args...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return buf.String(), err != nil
}
