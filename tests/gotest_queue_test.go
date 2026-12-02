package devflow_test

import (
	"context"
	"testing"
	"time"

	"webtyp.com/devflow"
)

func TestAcquireGoTestSlot_QueuesWhenCapacityReached(t *testing.T) {
	t.Setenv("WEBTYP_GOTEST_QUEUE_DIR", t.TempDir())
	t.Setenv("WEBTYP_GOTEST_NO_QUEUE", "")

	release1, waited1, err := devflow.AcquireGoTestSlot(context.Background(), 1)
	if err != nil {
		t.Fatalf("first AcquireGoTestSlot: %v", err)
	}
	if waited1 {
		t.Errorf("first caller should not wait")
	}

	// Second caller with maxSlots=1 must wait until release1 is called.
	done := make(chan bool, 1)
	go func() {
		release2, waited2, err := devflow.AcquireGoTestSlot(context.Background(), 1)
		if err != nil {
			t.Errorf("second AcquireGoTestSlot: %v", err)
			done <- false
			return
		}
		release2()
		done <- waited2
	}()

	time.Sleep(150 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("second caller acquired slot while first still held it")
	default:
	}

	release1()

	select {
	case waited2 := <-done:
		if !waited2 {
			t.Errorf("expected second caller to report waited=true")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second caller did not acquire slot after release")
	}
}
