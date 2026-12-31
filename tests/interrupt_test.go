//go:build !windows

package devflow_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"webtyp.com/devflow"
)

func TestRestoreOnInterrupt_PutsHeldFilesBack(t *testing.T) {
	if dir := os.Getenv("INTERRUPT_CHILD_DIR"); dir != "" {
		devflow.RestoreOnInterrupt(func(a ...any) { fmt.Println(a...) })
		if _, err := devflow.HoldModFiles(dir, []string{"go.mod", "go.sum"}); err != nil {
			t.Fatal(err)
		}
		done, err := devflow.HoldModFiles(dir, []string{"published.txt"})
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{"go.mod", "go.sum", "published.txt"} {
			if err := os.WriteFile(filepath.Join(dir, f), []byte("half written"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		done()
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		time.Sleep(5 * time.Second)
		t.Fatal("the interrupt did not end the process")
	}

	dir := t.TempDir()
	for _, f := range []string{"go.mod", "published.txt"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("before"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRestoreOnInterrupt_PutsHeldFilesBack$")
	cmd.Env = append(os.Environ(), "INTERRUPT_CHILD_DIR="+dir)
	out, _ := cmd.CombinedOutput()
	if code := cmd.ProcessState.ExitCode(); code != 130 {
		t.Fatalf("exit %d, want 130: %s", code, out)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "go.mod")); string(got) != "before" {
		t.Errorf("go.mod = %q, want it restored", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "go.sum")); !os.IsNotExist(err) {
		t.Errorf("go.sum did not exist before and must be removed: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "published.txt")); string(got) != "half written" {
		t.Errorf("a released file must be left alone, got %q", got)
	}
}
