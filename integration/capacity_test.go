//go:build integration

package integration_test

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/khoipn21/appointment/internal/scheduler"
)

// Supply an exact assignment outside the allocator, so each conflicting
// dimension can be exercised with both of the other resources free.
const insertRoutine = `
	INSERT INTO appointments (customer_id, vehicle_id, dealership_id, service_id,
		technician_id, bay_id, starts_at, ends_at, original_starts_at, idempotency_key)
	SELECT customer_id, id, 'riverside', 'routine', $2, $3,
		'2030-01-07 09:15Z', '2030-01-07 10:15Z', '2030-01-07 09:15Z', 'direct'
	FROM vehicles WHERE id = $1`

func TestDatabaseRejectsEachOverlapIndependently(t *testing.T) {
	w := openWorkshop(t)
	w.send(w.book(alex, "ev", ev("alex-ev", monday(9, 0)))).appointment(t, 201)
	for _, tc := range []struct {
		constraint, vehicle, tech, bay string
	}{
		{"bay_overlap", "sam-ev", "riverside-amy", "riverside-2"},
		{"technician_overlap", "sam-ev", "riverside-jay", "riverside-1"},
		{"vehicle_overlap", "alex-ev", "riverside-amy", "riverside-1"},
	} {
		_, err := w.db.Exec(t.Context(), insertRoutine, tc.vehicle, tc.tech, tc.bay)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "23P01" || pg.ConstraintName != tc.constraint {
			t.Fatalf("want %s exclusion violation, got %v", tc.constraint, err)
		}
	}
	w.counts(1, 1)
}

func TestOneBusyResourceBlocksTheEntireInterval(t *testing.T) {
	for _, tc := range []struct {
		name, vehicle, tech, bay, freeTech, freeBay string
	}{
		{"only EV bay busy", "alex-ev", "riverside-amy", "riverside-2", "riverside-jay", "riverside-1"},
		{"only qualified technician busy", "alex-ev", "riverside-jay", "riverside-1", "riverside-amy", "riverside-2"},
		{"only vehicle busy", "sam-ev", "riverside-amy", "riverside-1", "riverside-jay", "riverside-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := openWorkshop(t)
			b := ev("sam-ev", monday(9, 0))
			w.requireSlot(sam, b, true)
			if _, err := w.db.Exec(t.Context(), insertRoutine, tc.vehicle, tc.tech, tc.bay); err != nil {
				t.Fatal(err)
			}
			// The entire 09:15–10:15 reservation sits inside the requested
			// 09:00–10:30 interval. Checking only the endpoints would miss it.
			w.requireSlot(sam, b, false)
			w.send(w.book(sam, "contained", b)).problem(t, 409, "slot_unavailable")
			b.StartsAt = monday(10, 0)
			w.requireSlot(sam, b, false)
			w.send(w.book(sam, "partial", b)).problem(t, 409, "slot_unavailable")
			b.StartsAt = monday(10, 15)
			w.requireSlot(sam, b, true)
			w.send(w.book(sam, "adjacent", b)).appointment(t, 201)

			other := scheduler.Booking{VehicleID: "alex-car", DealershipID: "riverside", ServiceID: "routine", StartsAt: monday(9, 15)}
			w.requireSlot(alex, other, true)
			a := w.send(w.book(alex, "other", other)).appointment(t, 201)
			if a.TechnicianID != tc.freeTech || a.BayID != tc.freeBay {
				t.Fatalf("did not use the free pair: %+v", a)
			}
			w.counts(3, 2) // The direct reservation did not enqueue a job.
		})
	}
}

func TestBayAndTechnicianWindowsAreIndependent(t *testing.T) {
	w := openWorkshop(t)
	// Both resources work that morning but share only 75 minutes. No
	// qualifications or capabilities from the other pair may be borrowed.
	w.exec(`UPDATE technician_shifts SET closes_at = '10:15'
		WHERE technician_id = 'riverside-jay' AND iso_weekday = 1 AND opens_at = '08:00';
		UPDATE bay_shifts SET opens_at = '09:00'
		WHERE bay_id = 'riverside-2' AND iso_weekday = 1 AND opens_at = '08:00'`)
	for _, minute := range []int{45, 60} {
		b := ev("alex-ev", monday(8, minute))
		w.requireSlot(alex, b, false)
		w.send(w.book(alex, "morning", b)).problem(t, 409, "slot_unavailable")
	}
	b := ev("alex-ev", monday(12, 30))
	w.requireSlot(alex, b, true)
	w.send(w.book(alex, "afternoon", b)).appointment(t, 201)
}
