//go:build !windows

package devflow_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"webtyp.com/devflow"
)

// ownPublishQueue keeps the test out of the queue of the gopush that may be running it.
func ownPublishQueue(t *testing.T) {
	t.Setenv("WEBTYP_GOPUSH_QUEUE_DIR", t.TempDir())
	t.Setenv("WEBTYP_GOPUSH_TURN", "")
}

func TestWaitForPublishTurn_RunsInOrderOfArrival(t *testing.T) {
	ownPublishQueue(t)
	release, err := devflow.WaitForPublishTurn(context.Background(), "first", func(...any) {})
	if err != nil {
		t.Fatal(err)
	}

	order := make(chan string, 2)
	wait := func(name string) {
		said := make(chan string, 8)
		go func() {
			free, err := devflow.WaitForPublishTurn(context.Background(), name, func(a ...any) { said <- fmt.Sprint(a...) })
			if err != nil {
				order <- err.Error()
				return
			}
			order <- name
			free()
		}()
		select {
		case msg := <-said:
			if !strings.Contains(msg, "first (PID ") {
				t.Fatalf("%s was not told who is running: %q", name, msg)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s did not wait in the queue", name)
		}
	}
	wait("second")
	wait("third")

	release()
	for _, want := range []string{"second", "third"} {
		select {
		case got := <-order:
			if got != want {
				t.Fatalf("turn went to %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s never got the turn", want)
		}
	}
}

func TestWaitForPublishTurn_DeadTicketDoesNotBlock(t *testing.T) {
	ownPublishQueue(t)
	dead := filepath.Join(os.Getenv("WEBTYP_GOPUSH_QUEUE_DIR"), "000000000001.ticket")
	if err := os.WriteFile(dead, []byte("killed"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	release, err := devflow.WaitForPublishTurn(ctx, "next", func(...any) {})
	if err != nil {
		t.Fatal(err)
	}
	release()
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(dead), "*.ticket")); len(left) != 0 {
		t.Fatalf("tickets left behind: %v", left)
	}
}

func TestWaitForPublishTurn_CancelledLeavesTheQueue(t *testing.T) {
	ownPublishQueue(t)
	release, err := devflow.WaitForPublishTurn(context.Background(), "first", func(...any) {})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := devflow.WaitForPublishTurn(ctx, "gives up", func(...any) {}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
	left, _ := filepath.Glob(filepath.Join(os.Getenv("WEBTYP_GOPUSH_QUEUE_DIR"), "*.ticket"))
	if len(left) != 1 {
		t.Fatalf("want only the running ticket, got %v", left)
	}
}

// A child of the process that has the turn (a gate test that publishes) must not wait for its own parent.
func TestWaitForPublishTurn_ChildOfTheHolderDoesNotQueue(t *testing.T) {
	if os.Getenv("PUBLISH_TURN_CHILD") == "1" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		release, err := devflow.WaitForPublishTurn(ctx, "child", func(...any) {})
		if err != nil {
			t.Fatal(err)
		}
		release()
		return
	}
	ownPublishQueue(t)
	release, err := devflow.WaitForPublishTurn(context.Background(), "parent", func(...any) {})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	cmd := exec.Command(os.Args[0], "-test.run=^TestWaitForPublishTurn_ChildOfTheHolderDoesNotQueue$")
	cmd.Env = append(os.Environ(), "PUBLISH_TURN_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child waited behind its parent: %v\n%s", err, out)
	}
}
