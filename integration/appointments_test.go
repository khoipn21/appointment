//go:build integration

package integration_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/khoipn21/appointment/internal/scheduler"
)

func TestBookingChangesAndOriginalIntentReplay(t *testing.T) {
	w := openWorkshop(t)
	b := ev("alex-ev", monday(9, 0))
	w.send(w.request("POST", appointments, alex, b)).problem(t, 400, "invalid_idempotency_key")
	created := w.send(w.book(alex, "shared", b)).appointment(t, 201)
	want := scheduler.Appointment{
		ID: created.ID, CustomerID: "alex", VehicleID: b.VehicleID, DealershipID: b.DealershipID,
		ServiceID: b.ServiceID, TechnicianID: "riverside-jay", BayID: "riverside-2",
		StartsAt: b.StartsAt, EndsAt: monday(10, 30), Status: "confirmed", Version: 1,
	}
	if created != want {
		t.Fatalf("wrong assignment: got %+v, want %+v", created, want)
	}
	path := appointments + "/" + created.ID
	check := func(r response) {
		t.Helper()
		if got := r.appointment(t, 200); got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	}
	check(w.get(alex, path))
	w.requireSlot(alex, b, false)
	w.send(w.request("DELETE", path, alex, nil)).problem(t, 428, "if_match_required")
	check(w.send(w.move(alex, created.ID, `"1"`, b.StartsAt)))

	// Keys are customer-scoped. Sam takes the very next interval, preventing
	// a later move but not a move that overlaps only Alex's own reservation.
	other := w.send(w.book(sam, "shared", ev("sam-ev", want.EndsAt))).appointment(t, 201)
	if other.CustomerID != "sam" || other.ID == created.ID {
		t.Fatalf("key leaked across customers: %+v", other)
	}
	w.send(w.move(alex, created.ID, `"1"`, monday(9, 15))).problem(t, 409, "slot_unavailable")
	check(w.get(alex, path))
	w.counts(2, 2)
	want.StartsAt, want.EndsAt, want.Version = monday(8, 45), monday(10, 15), 2
	check(w.send(w.move(alex, created.ID, `"1"`, want.StartsAt)))
	w.send(w.cancel(alex, created.ID, `"1"`)).problem(t, 412, "stale_version")
	w.send(w.book(alex, "shared", ev(b.VehicleID, want.StartsAt))).problem(t, 409, "idempotency_key_reused")
	// Retry the original instant with a different offset, not the new time.
	retry := b
	retry.StartsAt = b.StartsAt.In(time.FixedZone("CET", 3600))
	check(w.send(w.book(alex, "shared", retry)))
	w.counts(2, 3)

	want.Status, want.Version = "cancelled", 3
	check(w.send(w.cancel(alex, created.ID, `"2"`)))
	w.send(w.move(alex, created.ID, `"3"`, b.StartsAt)).problem(t, 409, "not_changeable")
	if items := decode[[]scheduler.Appointment](t, w.get(alex, appointments), 200); len(items) != 1 || items[0] != want {
		t.Fatalf("wrong customer history: %+v", items)
	}
	w.requireSlot(alex, b, true)
	w.send(w.book(alex, "replacement", b)).appointment(t, 201)
	w.now.Store(monday(11, 0).Unix())
	check(w.send(w.book(alex, "shared", b)))
	w.counts(3, 5)

	for i, kind := range []string{"confirmed", "rescheduled", "cancelled"} {
		start := want.StartsAt
		if i == 0 {
			start = b.StartsAt
		}
		var recipient, actualKind string
		var actualStart time.Time
		err := w.db.QueryRow(t.Context(), `SELECT recipient, kind, starts_at FROM notification_jobs
			WHERE appointment_id = $1::text::uuid AND version = $2`, created.ID, i+1).Scan(&recipient, &actualKind, &actualStart)
		if err != nil || recipient != "alex@example.test" || actualKind != kind || !actualStart.Equal(start) {
			t.Fatalf("job v%d: got %s %s %v (%v), want Alex's %s at %v", i+1, recipient, actualKind, actualStart, err, kind, start)
		}
	}
}

func TestOutboxFailureRollsBackReservationAndKey(t *testing.T) {
	w := openWorkshop(t)
	b := ev("alex-ev", monday(9, 0))
	// Fail only the job insert, after the appointment write. NOT VALID lets
	// us repeat the fault on a move without invalidating an existing job.
	const reject = `ALTER TABLE notification_jobs ADD CONSTRAINT reject_new_jobs CHECK (false) NOT VALID`
	const restore = `ALTER TABLE notification_jobs DROP CONSTRAINT reject_new_jobs`
	w.exec(reject)
	failed := w.send(w.book(alex, "retry", b))
	failed.problem(t, 500, "internal_error")
	if bytes.Contains(failed.body, []byte("reject_new_jobs")) || bytes.Contains(failed.body, []byte("notification_jobs")) {
		t.Fatalf("internal failure leaked to client: %s", failed.body)
	}
	w.counts(0, 0)
	w.requireSlot(alex, b, true)
	w.exec(restore)
	a := w.send(w.book(alex, "retry", b)).appointment(t, 201)
	w.exec(reject)
	w.send(w.move(alex, a.ID, `"1"`, monday(13, 0))).problem(t, 500, "internal_error")
	w.send(w.cancel(alex, a.ID, `"1"`)).problem(t, 500, "internal_error")
	if got := w.get(alex, appointments+"/"+a.ID).appointment(t, 200); got != a {
		t.Fatalf("failed mutation persisted: %+v", got)
	}
	w.counts(1, 1)
	w.exec(restore)
	w.send(w.move(alex, a.ID, `"1"`, monday(13, 0))).appointment(t, 200)
	w.counts(1, 2)
}
