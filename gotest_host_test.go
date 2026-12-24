// Root-level test (justified): exercises unexported goTestHostSlotsFor with synthetic device.Profile values.

package devflow

import (
	"context"
	"testing"
	"time"

	"webtyp.com/device"
)

func TestGoTestHostSlots_DynamicWithoutFixedCap(t *testing.T) {
	cases := []struct {
		name    string
		profile device.Profile
		want    int
	}{
		{name: "low_ram_clamps_to_1", profile: device.Profile{Cores: 8, AvailableMemoryGB: 0.5}, want: 1},
		{name: "medium_host", profile: device.Profile{Cores: 16, AvailableMemoryGB: 9.0}, want: 6},
		{name: "large_host_scales_past_4", profile: device.Profile{Cores: 32, AvailableMemoryGB: 32.0}, want: 16},
	}
	for _, tc := range cases {
		if got := goTestHostSlotsFor(tc.profile); got != tc.want {
			t.Errorf("%s: goTestHostSlotsFor(%+v) = %d, want %d", tc.name, tc.profile, got, tc.want)
		}
	}
}

func TestAcquireGoTestSlot_RespectsLimitAndReleases(t *testing.T) {
	t.Setenv("WEBTYP_GOTEST_QUEUE_DIR", t.TempDir())
	t.Setenv("WEBTYP_GOTEST_NO_QUEUE", "")

	r1, _, err := AcquireGoTestSlot(context.Background(), 2)
	if err != nil {
		t.Fatal(err)
	}
	r2, _, err := AcquireGoTestSlot(context.Background(), 2)
	if err != nil {
		r1()
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	if _, _, err := AcquireGoTestSlot(ctx, 2); err == nil {
		r1()
		r2()
		t.Fatal("third caller acquired a slot when limit=2")
	}

	r1()
	r3, _, err := AcquireGoTestSlot(context.Background(), 2)
	if err != nil {
		r2()
		t.Fatalf("slot was not returned after release: %v", err)
	}
	r2()
	r3()
}
