//go:build integration

package integration_test

import (
	"slices"
	"testing"
	"time"

	"github.com/khoipn21/appointment/internal/scheduler"
)

func (w *workshop) slots(token string, b scheduler.Booking, date string) []scheduler.Slot {
	w.t.Helper()
	r := w.availability(token, b, date)
	items := decode[[]scheduler.Slot](w.t, r, 200)
	if items == nil || r.header.Get("Cache-Control") != "no-store" {
		w.t.Fatalf("want uncached availability array, got %v: %s", r.header, r.body)
	}
	return items
}

func (w *workshop) requireSlot(token string, b scheduler.Booking, want bool) {
	w.t.Helper()
	slots := w.slots(token, b, b.StartsAt.Format(time.DateOnly))
	found := slices.ContainsFunc(slots, func(s scheduler.Slot) bool { return s.StartsAt.Equal(b.StartsAt) })
	if found != want {
		w.t.Fatalf("%+v: want available=%t, got %v", b, want, slots)
	}
}

func TestEntireServiceMustFitOneWorkingWindow(t *testing.T) {
	w := openWorkshop(t)
	w.now.Store(monday(9, 0).Unix())
	b := ev("alex-ev", monday(9, 0))
	slots := w.slots(alex, b, "2030-01-07")
	for _, tc := range []struct {
		start  time.Time
		status int
	}{
		{monday(9, 0), 422}, {monday(9, 1), 422},
		{monday(10, 45), 409}, {monday(12, 15), 409}, {monday(15, 45), 409},
		{monday(10, 30), 201}, {monday(12, 30), 201}, {monday(15, 30), 201},
	} {
		b.StartsAt = tc.start
		listed := slices.ContainsFunc(slots, func(s scheduler.Slot) bool { return s.StartsAt.Equal(tc.start) })
		if listed != (tc.status == 201) {
			t.Fatalf("unexpected availability at %s: %t", tc.start, listed)
		}
		r := w.send(w.book(alex, tc.start.Format("15:04"), b))
		switch tc.status {
		case 422:
			r.problem(t, 422, "invalid_details")
		case 409:
			r.problem(t, 409, "slot_unavailable")
		case 201:
			a := r.appointment(t, 201)
			if a.StartsAt != tc.start || a.EndsAt != tc.start.Add(90*time.Minute) {
				t.Fatalf("requested %s, booked %s to %s", tc.start, a.StartsAt, a.EndsAt)
			}
		}
	}
	w.counts(3, 3)
}

func TestClosureAndMissingShiftsDenyBothSearchAndBooking(t *testing.T) {
	w := openWorkshop(t)
	w.now.Store(time.Date(2026, 12, 24, 7, 0, 0, 0, time.UTC).Unix())
	for _, day := range []int{25, 26} { // Closed Friday, then an unstaffed Saturday.
		start := time.Date(2026, 12, day, 9, 0, 0, 0, time.UTC)
		b := ev("alex-ev", start)
		date := start.Format(time.DateOnly)
		if slots := w.slots(alex, b, date); len(slots) != 0 {
			t.Fatalf("unexpected slots on %s: %v", date, slots)
		}
		w.send(w.book(alex, date, b)).problem(t, 409, "slot_unavailable")
	}
}

func TestHorizonUsesDealerDatesNotElapsedHours(t *testing.T) {
	w := openWorkshop(t)
	// Tuesday January 8 in Paris, still Monday in UTC. April 8 at opening
	// is day 90 despite being more than 90*24 hours away.
	w.now.Store(monday(23, 30).Unix())
	b := scheduler.Booking{VehicleID: "alex-ev", DealershipID: "harbour", ServiceID: "routine",
		StartsAt: time.Date(2030, 4, 8, 6, 0, 0, 0, time.UTC)}
	w.availability(alex, b, "2030-01-07").problem(t, 422, "invalid_details")
	w.requireSlot(alex, b, true)
	a := w.send(w.book(alex, "day-90", b)).appointment(t, 201)
	if a.StartsAt != b.StartsAt || a.EndsAt != b.StartsAt.Add(time.Hour) {
		t.Fatalf("wrong Paris opening slot: %+v", a)
	}
	b.StartsAt = b.StartsAt.AddDate(0, 0, 1)
	w.availability(alex, b, "2030-04-09").problem(t, 422, "invalid_details")
	w.send(w.book(alex, "day-91", b)).problem(t, 422, "invalid_details")
	w.send(w.move(alex, a.ID, `"1"`, b.StartsAt)).problem(t, 422, "invalid_details")
	w.counts(1, 1)
}

func TestLondonTransitionDaysUseElapsedServiceTime(t *testing.T) {
	w := openWorkshop(t)
	// The normal diary is closed on Sundays. One uninterrupted shift across
	// the clock change lasts three hours in March and five in October.
	w.exec(`INSERT INTO technician_shifts VALUES ('riverside-jay', 7, '00:00', '04:00');
		INSERT INTO bay_shifts VALUES ('riverside-2', 7, '00:00', '04:00')`)
	b := scheduler.Booking{VehicleID: "alex-ev", DealershipID: "riverside", ServiceID: "routine"}
	for _, tc := range []struct {
		date  string
		first time.Time
		count int
	}{
		{"2026-03-29", time.Date(2026, 3, 29, 0, 0, 0, 0, time.UTC), 9},
		{"2026-10-25", time.Date(2026, 10, 24, 23, 0, 0, 0, time.UTC), 17},
	} {
		w.now.Store(tc.first.Add(-time.Hour).Unix())
		slots := w.slots(alex, b, tc.date)
		if len(slots) != tc.count {
			t.Fatalf("%s: got %d slots, want %d", tc.date, len(slots), tc.count)
		}
		for i, s := range slots {
			start := tc.first.Add(time.Duration(i) * 15 * time.Minute)
			if s.StartsAt != start || s.EndsAt != start.Add(time.Hour) {
				t.Fatalf("%s slot %d: %+v, want one hour from %s", tc.date, i, s, start)
			}
		}
	}
	// Both 01:30 starts are bookable back to back, not aliases of each other.
	b.StartsAt = time.Date(2026, 10, 25, 1, 30, 0, 0, time.FixedZone("BST", 3600))
	first := w.send(w.book(alex, "bst", b)).appointment(t, 201)
	b.StartsAt = time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC)
	second := w.send(w.book(alex, "gmt", b)).appointment(t, 201)
	if first.EndsAt != second.StartsAt || second.StartsAt != b.StartsAt || first.StartsAt != b.StartsAt.Add(-time.Hour) {
		t.Fatalf("repeated hour lost: %+v, %+v", first, second)
	}
}
