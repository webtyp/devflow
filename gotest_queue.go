package devflow

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"webtyp.com/device"
)

const (
	gotestMemPerSlotGB = 1.5
	gotestCPUsPerSlot  = 2
	gotestMaxSlots     = 4
	gotestQueuePoll    = 100 * time.Millisecond
)

// GoTestHostSlots returns how many concurrent gotest processes fit on this machine right now,
// based on device.Detect() (available RAM and logical CPUs), clamped to [1, gotestMaxSlots].
func GoTestHostSlots() int {
	p, err := device.Detect()
	if err != nil {
		return 1
	}
	n := p.Slots(gotestMemPerSlotGB, gotestCPUsPerSlot)
	if n < 1 {
		return 1
	}
	if n > gotestMaxSlots {
		return gotestMaxSlots
	}
	return n
}

func gotestQueueDir() string {
	if v := os.Getenv("WEBTYP_GOTEST_QUEUE_DIR"); v != "" {
		_ = os.MkdirAll(v, 0o700)
		return v
	}
	dir := filepath.Join(os.TempDir(), fmt.Sprintf("webtyp-gotest-%d", os.Getuid()))
	_ = os.MkdirAll(dir, 0o700)
	return dir
}

// AcquireGoTestSlot waits until the host has capacity for another gotest process,
// returning a release function and whether the caller had to wait in queue.
// Kernel flock releases the slot automatically if the process exits or is killed.
func AcquireGoTestSlot(ctx context.Context, maxSlots int) (release func(), waited bool, err error) {
	if os.Getenv("WEBTYP_GOTEST_NO_QUEUE") == "1" {
		return func() {}, false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	dir := gotestQueueDir()
	for {
		limit := maxSlots
		if limit <= 0 {
			limit = GoTestHostSlots()
		}
		for i := 0; i < limit; i++ {
			f, openErr := os.OpenFile(filepath.Join(dir, fmt.Sprintf("slot-%d.lock", i)), os.O_CREATE|os.O_RDWR, 0o600)
			if openErr != nil {
				return func() {}, waited, openErr
			}
			if gotestFlockTryExclusive(f) {
				return func() {
					gotestFlockUnlock(f)
					_ = f.Close()
				}, waited, nil
			}
			_ = f.Close()
		}
		waited = true
		select {
		case <-ctx.Done():
			return func() {}, waited, ctx.Err()
		case <-time.After(gotestQueuePoll):
		}
	}
}

// acquireGoTestHost waits until no other gotest holds a slot and takes them all, so the caller has the whole host:
// the stories pass, because apptest already runs the stories in parallel up to the host's capacity, and sharing it
// with other gotest processes made them time out. Slots are taken in order, so two callers never deadlock; the
// caller must hold none.
func acquireGoTestHost(ctx context.Context) (release func(), err error) {
	if os.Getenv("WEBTYP_GOTEST_NO_QUEUE") == "1" {
		return func() {}, nil
	}
	dir := gotestQueueDir()
	var held []*os.File
	release = func() {
		for _, f := range held {
			gotestFlockUnlock(f)
			_ = f.Close()
		}
	}
	for i := 0; i < gotestMaxSlots; i++ {
		f, openErr := os.OpenFile(filepath.Join(dir, fmt.Sprintf("slot-%d.lock", i)), os.O_CREATE|os.O_RDWR, 0o600)
		if openErr != nil {
			release()
			return func() {}, openErr
		}
		for !gotestFlockTryExclusive(f) {
			select {
			case <-ctx.Done():
				_ = f.Close()
				release()
				return func() {}, ctx.Err()
			case <-time.After(gotestQueuePoll):
			}
		}
		held = append(held, f)
	}
	return release, nil
}
