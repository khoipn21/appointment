//go:build integration

package notify

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/khoipn21/appointment/internal/scheduler"
	"github.com/khoipn21/appointment/internal/testdb"
)

func TestLeaseRecoveryAndSupersession(t *testing.T) {
	pool := testdb.Open(t)
	ctx := t.Context()
	start := time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC) // Monday in London
	store := scheduler.NewWithClock(pool, func() time.Time { return start.Add(-24 * time.Hour) })
	booking, _, err := store.Book(ctx, "alex", "notify-lease", scheduler.Booking{
		VehicleID: "alex-ev", DealershipID: "riverside", ServiceID: "ev-check", StartsAt: start,
	})
	if err != nil {
		t.Fatal(err)
	}
	next := func() job {
		t.Helper()
		j, err := claim(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	// Advance only this row's due time, without sleeping or changing the DB clock.
	expire := func(id int64) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE notification_jobs SET available_at = now() - interval '1 hour' WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}

	first := next()
	if first.appointmentID != booking.ID || first.kind != "confirmed" || first.obsolete {
		t.Fatal("expected the current booking confirmation")
	}
	if _, err := claim(ctx, pool); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("leased confirmation was not reserved: %v", err)
	}
	expire(first.id)
	second := next()
	if err := first.finish(ctx, pool, delivered); !errors.Is(err, errLeaseLost) {
		t.Fatalf("stale worker could acknowledge the newer lease: %v", err)
	}
	if err := second.finish(ctx, pool, retry); err != nil {
		t.Fatal(err)
	}

	moved, err := store.Reschedule(ctx, "alex", booking.ID, booking.Version, start.Add(15*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Cancel(ctx, "alex", booking.ID, moved.Version); err != nil {
		t.Fatal(err)
	}
	expire(second.id)
	for _, kind := range []string{"confirmed", "rescheduled"} {
		j := next()
		if j.kind != kind || !j.obsolete {
			t.Fatalf("expected obsolete %s, got %s (obsolete=%t)", kind, j.kind, j.obsolete)
		}
		if err := j.finish(ctx, pool, superseded); err != nil {
			t.Fatal(err)
		}
	}
	latest := next()
	if latest.kind != "cancelled" || latest.obsolete || !latest.startsAt.Equal(moved.StartsAt) {
		t.Fatal("expected a cancellation for the revised booking time")
	}
	if err := latest.finish(ctx, pool, delivered); err != nil {
		t.Fatal(err)
	}
	if err := latest.finish(ctx, pool, failed); !errors.Is(err, errLeaseLost) {
		t.Fatalf("a terminal delivery could be overwritten: %v", err)
	}
	var retired, sent int
	if err := pool.QueryRow(ctx, `SELECT count(superseded_at), count(delivered_at) FROM notification_jobs
		WHERE appointment_id = $1`, booking.ID).Scan(&retired, &sent); err != nil {
		t.Fatal(err)
	}
	if retired != 2 || sent != 1 {
		t.Fatalf("got %d superseded, %d delivered; want 2, 1", retired, sent)
	}
}
