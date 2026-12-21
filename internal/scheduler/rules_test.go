package scheduler

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestReplayAfterMoveAndCancellation(t *testing.T) {
	original := time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC)
	current := Appointment{
		VehicleID: "car", DealershipID: "dealer", ServiceID: "routine",
		StartsAt: original.Add(time.Hour), Status: "cancelled", Version: 3,
	}
	// The two occurrences of 01:30 at the end of summer time are distinct.
	retry := Booking{
		VehicleID: "car", DealershipID: "dealer", ServiceID: "routine",
		StartsAt: time.Date(2026, 10, 25, 1, 30, 0, 0, time.FixedZone("BST", 3600)),
	}
	if !retry.matches(&current, original) {
		t.Fatal("the original instant in another offset should replay")
	}
	for _, change := range []func(*Booking){
		func(b *Booking) { b.StartsAt = current.StartsAt },
		func(b *Booking) { b.VehicleID = "other" },
		func(b *Booking) { b.DealershipID = "other" },
		func(b *Booking) { b.ServiceID = "other" },
	} {
		changed := retry
		change(&changed)
		if changed.matches(&current, original) {
			t.Errorf("changed intent accepted: %+v", changed)
		}
	}
}

func TestChangeRequiresCurrentVersionAndFutureConfirmedStart(t *testing.T) {
	now := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		status  string
		version int
		until   time.Duration
		want    error
	}{
		{"confirmed", 2, time.Nanosecond, nil},
		{"confirmed", 2, 0, ErrNotChangeable},
		{"confirmed", 2, -time.Minute, ErrNotChangeable},
		{"cancelled", 2, time.Hour, ErrNotChangeable},
		{"confirmed", 1, time.Hour, ErrStale},
		{"cancelled", 1, time.Hour, ErrStale},
	} {
		a := Appointment{Version: 2, Status: tc.status, StartsAt: now.Add(tc.until)}
		if got := a.canChange(tc.version, now); !errors.Is(got, tc.want) {
			t.Errorf("%+v: got %v", tc, got)
		}
	}
}

func TestIdempotencyKeyBoundaries(t *testing.T) {
	if !ValidIdempotencyKey("!") || !ValidIdempotencyKey(strings.Repeat("~", 128)) {
		t.Fatal("rejected a valid key at the length or character boundary")
	}
	for _, key := range []string{"", "a b", "a\tb", "a\x7f", "café", strings.Repeat("x", 129)} {
		if ValidIdempotencyKey(key) {
			t.Errorf("accepted key %q", key)
		}
	}
}
