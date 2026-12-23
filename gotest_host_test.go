// Root-level test (justified): exercises acquireGoTestHost — the stories pass's wait for the whole host is
// internal to gotest; observing it through the public API would need two real gotest runs of an app with stories.

package devflow

import (
	"context"
	"testing"
	"time"
)

func TestGotestStories_WaitForTheWholeHost(t *testing.T) {
	t.Setenv("WEBTYP_GOTEST_QUEUE_DIR", t.TempDir())
	t.Setenv("WEBTYP_GOTEST_NO_QUEUE", "")

	other, _, err := AcquireGoTestSlot(context.Background(), 1) // another gotest is running
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan func(), 1)
	go func() {
		release, err := acquireGoTestHost(context.Background())
		if err != nil {
			t.Error(err)
		}
		got <- release
	}()
	select {
	case <-got:
		t.Fatal("the stories took the host while another gotest held a slot")
	case <-time.After(300 * time.Millisecond):
	}
	other()
	var releaseHost func()
	select {
	case releaseHost = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the stories never got the host after the other gotest ended")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, _, err := AcquireGoTestSlot(ctx, gotestMaxSlots); err == nil {
		t.Fatal("another gotest started while the stories held the host")
	}
	releaseHost()
	release, _, err := AcquireGoTestSlot(context.Background(), gotestMaxSlots)
	if err != nil {
		t.Fatalf("the host was not given back: %v", err)
	}
	release()
}
