//go:build integration

package integration_test

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/khoipn21/appointment/internal/scheduler"
)

// contend starts real requests behind a held transaction. Only release it
// once PostgreSQL sees all of them waiting, including at least one directly
// blocked by the holder (later row-lock waiters can queue behind each other).
func (w *workshop) contend(hold string, release func(pgx.Tx, context.Context) error, requests ...*http.Request) []response {
	t := w.t
	t.Helper()
	tx, err := w.db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	defer func() {
		if err := tx.Rollback(t.Context()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Error(err)
		}
	}()
	if _, err := tx.Exec(t.Context(), hold); err != nil {
		t.Fatal(err)
	}
	results := make([]response, len(requests))
	for i, req := range requests {
		wg.Go(func() { results[i] = w.send(req) })
	}

	// Observe from a separate connection so each query gets fresh activity
	// data. The application name is unique to this test's database schema.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var waiting, direct int
	for waiting != len(requests) || direct == 0 {
		err := w.db.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE $1::int = ANY(pg_blocking_pids(pid)))
			FROM pg_stat_activity WHERE application_name = current_setting('application_name')
			AND wait_event_type = 'Lock'`, tx.Conn().PgConn().PID()).Scan(&waiting, &direct)
		if err != nil {
			t.Fatalf("waiting for contention (%d/%d blocked, %d directly): %v", waiting, len(requests), direct, err)
		}
	}
	if err := release(tx, t.Context()); err != nil {
		t.Fatal(err)
	}
	return results
}

func (w *workshop) race(requests ...*http.Request) []response {
	w.t.Helper()
	return w.contend(`SELECT id FROM customers FOR UPDATE`, pgx.Tx.Rollback, requests...)
}

func (w *workshop) raceTwo(success int, first, second *http.Request) (scheduler.Appointment, response) {
	w.t.Helper()
	results := w.race(first, second)
	if results[1].status == success {
		results[0], results[1] = results[1], results[0]
	}
	return results[0].appointment(w.t, success), results[1]
}

func TestConcurrentRetriesCommitOnce(t *testing.T) {
	w := openWorkshop(t)
	b := ev("alex-ev", monday(9, 0))
	created, retry := w.raceTwo(201, w.book(alex, "same", b), w.book(alex, "same", b))
	if got := retry.appointment(t, 200); got != created {
		t.Fatalf("different result on concurrent retry: %+v vs %+v", got, created)
	}
	w.counts(1, 1)
}

func TestOneVehicleRacingAcrossDealerships(t *testing.T) {
	for _, tc := range []struct{ secondKey, code string }{
		{"different", "slot_unavailable"}, {"same", "idempotency_key_reused"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			w := openWorkshop(t)
			first := scheduler.Booking{VehicleID: "alex-ev", DealershipID: "riverside", ServiceID: "routine", StartsAt: monday(9, 0)}
			second := first
			second.DealershipID = "harbour"
			w.requireSlot(alex, first, true)
			w.requireSlot(alex, second, true)
			_, loser := w.raceTwo(201, w.book(alex, "same", first), w.book(alex, tc.secondKey, second))
			loser.problem(t, 409, tc.code)
			w.requireSlot(alex, first, false)
			w.requireSlot(alex, second, false)
			w.counts(1, 1)
		})
	}
}

func TestThreeVehiclesCompeteForTwoPairs(t *testing.T) {
	w := openWorkshop(t)
	var requests []*http.Request
	vehicles := []string{"alex-car", "sam-ev", "alex-ev"}
	for i, token := range []string{alex, sam, alex} {
		b := scheduler.Booking{VehicleID: vehicles[i], DealershipID: "riverside", ServiceID: "routine", StartsAt: monday(9, 0)}
		w.requireSlot(token, b, true)
		requests = append(requests, w.book(token, vehicles[i], b))
	}
	var winners []scheduler.Appointment
	for i, r := range w.race(requests...) {
		if r.status == 409 {
			r.problem(t, 409, "slot_unavailable")
			continue
		}
		a := r.appointment(t, 201)
		if a.VehicleID != vehicles[i] || a.StartsAt != monday(9, 0) || a.EndsAt != monday(10, 0) {
			t.Fatalf("unexpected allocation: %+v", a)
		}
		winners = append(winners, a)
	}
	if len(winners) != 2 || winners[0].TechnicianID == winners[1].TechnicianID || winners[0].BayID == winners[1].BayID {
		t.Fatalf("want two independent pairs, got %+v", winners)
	}
	w.counts(2, 2)
}

func TestConcurrentChangesConsumeOneVersion(t *testing.T) {
	w := openWorkshop(t)
	b := ev("alex-ev", monday(9, 0))
	created := w.send(w.book(alex, "original", b))
	a := created.appointment(t, 201)
	tag := created.header.Get("ETag")
	winner, loser := w.raceTwo(200, w.move(alex, a.ID, tag, monday(13, 0)), w.cancel(alex, a.ID, tag))
	loser.problem(t, 412, "stale_version")
	if winner.ID != a.ID || winner.Version != 2 ||
		!(winner.Status == "cancelled" && winner.StartsAt == b.StartsAt || winner.Status == "confirmed" && winner.StartsAt == monday(13, 0)) {
		t.Fatalf("invalid winning change: %+v", winner)
	}
	if current := w.send(w.book(alex, "original", b)).appointment(t, 200); current != winner {
		t.Fatalf("retry returned %+v instead of %+v", current, winner)
	}
	w.counts(1, 2)
}

func TestWaiterSeesOnlyCommittedCapacityRelease(t *testing.T) {
	for _, tc := range []struct {
		name      string
		finish    func(pgx.Tx, context.Context) error
		available bool
	}{
		{"commit", pgx.Tx.Commit, true}, {"rollback", pgx.Tx.Rollback, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := openWorkshop(t)
			w.send(w.book(sam, "occupied", ev("sam-ev", monday(9, 0)))).appointment(t, 201)
			b := ev("alex-ev", monday(9, 0))
			w.requireSlot(alex, b, false)
			const release = `SELECT id FROM dealerships WHERE id = 'riverside' FOR UPDATE;
				UPDATE appointments SET status = 'cancelled', version = version + 1 WHERE customer_id = 'sam'`
			r := w.contend(release, tc.finish, w.book(alex, "waiting", b))[0]
			if tc.available {
				r.appointment(t, 201)
			} else {
				r.problem(t, 409, "slot_unavailable")
			}
		})
	}
}

func TestStartTimeIsCheckedAfterLocks(t *testing.T) {
	w := openWorkshop(t)
	b := ev("alex-ev", monday(9, 0))
	advance := func(tx pgx.Tx, ctx context.Context) error {
		w.now.Store(b.StartsAt.Unix())
		return tx.Commit(ctx)
	}
	r := w.contend(`SELECT id FROM dealerships WHERE id = 'riverside' FOR UPDATE`, advance, w.book(alex, "waiting", b))[0]
	r.problem(t, 422, "invalid_details")
	w.counts(0, 0)

	b.StartsAt = monday(10, 0)
	a := w.send(w.book(alex, "later", b)).appointment(t, 201)
	r = w.contend(`SELECT id FROM appointments FOR UPDATE`, advance, w.cancel(alex, a.ID, `"1"`))[0]
	r.problem(t, 409, "not_changeable")
	if got := w.get(alex, appointments+"/"+a.ID).appointment(t, 200); got != a {
		t.Fatalf("appointment changed after starting: %+v", got)
	}
	w.counts(1, 1)
}
func TestTwoCustomersRaceForLastEVSlot(t *testing.T) {
	w := openWorkshop(t)
	start := monday(10, 30)
	cases := []struct {
		token, customer, key string
		booking             scheduler.Booking
	}{
		{alex, "alex", "alex-last-slot", ev("alex-ev", start)},
		{sam, "sam", "sam-last-slot", ev("sam-ev", start)},
	}
	for _, tc := range cases {
		w.requireSlot(tc.token, tc.booking, true)
	}

	results := w.race(w.book(cases[0].token, cases[0].key, cases[0].booking),
		w.book(cases[1].token, cases[1].key, cases[1].booking))
	var winner scheduler.Appointment
	winnerIndex, loserIndex := -1, -1
	for i, result := range results {
		switch result.status {
		case http.StatusCreated:
			if winnerIndex != -1 {
				t.Fatalf("both requests won: %+v", results)
			}
			winner = result.appointment(t, http.StatusCreated)
			winnerIndex = i
		case http.StatusConflict:
			result.problem(t, http.StatusConflict, "slot_unavailable")
			loserIndex = i
		default:
			result.expect(t, http.StatusCreated)
		}
	}
	if winnerIndex == -1 || loserIndex == -1 {
		t.Fatalf("want exactly one winner and one loser: %+v", results)
	}
	want := scheduler.Appointment{
		ID: winner.ID, CustomerID: cases[winnerIndex].customer, VehicleID: cases[winnerIndex].booking.VehicleID,
		DealershipID: "riverside", ServiceID: "ev-check", TechnicianID: "riverside-jay", BayID: "riverside-2",
		StartsAt: start, EndsAt: monday(12, 0), Status: "confirmed", Version: 1,
	}
	if winner != want {
		t.Fatalf("wrong winning assignment: got %+v, want %+v", winner, want)
	}
	if got := w.get(cases[winnerIndex].token, appointments+"/"+winner.ID).appointment(t, http.StatusOK); got != winner {
		t.Fatalf("committed winner differs: got %+v, want %+v", got, winner)
	}
	if appointments := decode[[]scheduler.Appointment](t, w.get(cases[loserIndex].token, appointments), http.StatusOK); len(appointments) != 0 {
		t.Fatalf("loser has leaked appointments: %+v", appointments)
	}
	w.requireSlot(alex, cases[0].booking, false)
	w.requireSlot(sam, cases[1].booking, false)
	w.counts(1, 1)
}
