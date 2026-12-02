package devflow

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	storiesPassLabel  = "stories"
	storiesMinTimeout = 180
)

// hasStoriesTests reports whether rootDir has a tests/ package containing at least one
// //go:build stories test file.
func hasStoriesTests(rootDir string) bool {
	testsDir := filepath.Join(rootDir, "tests")
	entries, err := os.ReadDir(testsDir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(testsDir, e.Name()))
		if err != nil {
			continue
		}
		if hasStoriesBuildTag(string(data)) {
			return true
		}
	}
	return false
}

func hasStoriesBuildTag(src string) bool {
	for _, line := range strings.Split(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "package ") {
			return false
		}
		if strings.HasPrefix(trimmed, "//go:build ") && strings.Contains(trimmed, "stories") {
			return true
		}
	}
	return false
}

// runStoriesTests runs E2E user stories (`go test -tags stories ./tests/`).
func (g *Go) runStoriesTests(timeoutSec int) (string, bool) {
	tSec := timeoutSec * 4
	if tSec < storiesMinTimeout {
		tSec = storiesMinTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(tSec+30)*time.Second)
	defer cancel()

	args := []string{"test", "-v", "-tags=stories", "-count=1", fmt.Sprintf("-timeout=%ds", tSec), "./tests/"}
	cmd := GoTestCmdFn(ctx, g.rootDir, "go", args...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return buf.String(), err != nil
}
