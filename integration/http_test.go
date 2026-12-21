//go:build integration

package integration_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/khoipn21/appointment/internal/httpapi"
	"github.com/khoipn21/appointment/internal/scheduler"
	"github.com/khoipn21/appointment/internal/testdb"
)

const (
	alex         = "demo-alex"
	sam          = "demo-sam"
	appointments = "/v1/appointments"
)

// Winter in London: wall time and UTC coincide, except in the zone-specific tests.
func monday(hour, minute int) time.Time {
	return time.Date(2030, 1, 7, hour, minute, 0, 0, time.UTC)
}

func ev(vehicle string, start time.Time) scheduler.Booking {
	return scheduler.Booking{VehicleID: vehicle, DealershipID: "riverside", ServiceID: "ev-check", StartsAt: start}
}

type workshop struct {
	t      *testing.T
	db     *pgxpool.Pool
	server *httptest.Server
	now    atomic.Int64
}

func openWorkshop(t *testing.T) *workshop {
	t.Helper()
	w := &workshop{t: t, db: testdb.Open(t)}
	w.now.Store(monday(7, 0).Unix())
	store := scheduler.NewWithClock(w.db, func() time.Time { return time.Unix(w.now.Load(), 0).UTC() })
	w.server = httptest.NewServer(httpapi.New(store, w.db, slog.New(slog.DiscardHandler)))
	w.server.Client().Timeout = 7 * time.Second
	t.Cleanup(w.server.Close)
	return w
}

func (w *workshop) exec(sql string) {
	w.t.Helper()
	if _, err := w.db.Exec(w.t.Context(), sql); err != nil {
		w.t.Fatal(err)
	}
}

func (w *workshop) counts(appointments, jobs int) {
	w.t.Helper()
	var a, j int
	if err := w.db.QueryRow(w.t.Context(), `SELECT (SELECT count(*) FROM appointments),
		(SELECT count(*) FROM notification_jobs)`).Scan(&a, &j); err != nil {
		w.t.Fatal(err)
	}
	if a != appointments || j != jobs {
		w.t.Fatalf("persisted %d appointments, %d jobs; want %d, %d", a, j, appointments, jobs)
	}
}

func (w *workshop) request(method, path, token string, body any) *http.Request {
	w.t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			w.t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	r, err := http.NewRequestWithContext(w.t.Context(), method, w.server.URL+path, reader)
	if err != nil {
		w.t.Fatal(err)
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	return r
}

func (w *workshop) book(token, key string, b scheduler.Booking) *http.Request {
	r := w.request("POST", appointments, token, b)
	r.Header.Set("Idempotency-Key", key)
	return r
}

func (w *workshop) move(token, id, etag string, start time.Time) *http.Request {
	r := w.request("PATCH", appointments+"/"+id, token, map[string]time.Time{"starts_at": start})
	r.Header.Set("If-Match", etag)
	return r
}

func (w *workshop) cancel(token, id, etag string) *http.Request {
	r := w.request("DELETE", appointments+"/"+id, token, nil)
	r.Header.Set("If-Match", etag)
	return r
}

func (w *workshop) get(token, path string) response {
	return w.send(w.request("GET", path, token, nil))
}

func (w *workshop) availability(token string, b scheduler.Booking, date string) response {
	q := url.Values{"vehicle_id": {b.VehicleID}, "dealership_id": {b.DealershipID}, "service_id": {b.ServiceID}, "date": {date}}
	return w.get(token, "/v1/availability?"+q.Encode())
}

type response struct {
	status int
	header http.Header
	body   []byte
	err    error
}

// Concurrent callers collect transport failures for assertion on the test goroutine.
func (w *workshop) send(req *http.Request) response {
	r, err := w.server.Client().Do(req)
	if err != nil {
		return response{err: err}
	}
	defer r.Body.Close()
	data, err := io.ReadAll(r.Body)
	return response{r.StatusCode, r.Header, data, err}
}

func (r response) expect(t *testing.T, status int) {
	t.Helper()
	if r.err != nil {
		t.Fatal(r.err)
	}
	if r.status != status {
		t.Fatalf("got HTTP %d: %s; want %d", r.status, r.body, status)
	}
}

func decode[T any](t *testing.T, r response, status int) T {
	t.Helper()
	r.expect(t, status)
	var item T
	if err := json.Unmarshal(r.body, &item); err != nil {
		t.Fatalf("invalid response %s: %v", r.body, err)
	}
	return item
}

func (r response) problem(t *testing.T, status int, code string) {
	t.Helper()
	p := decode[struct {
		Status       int
		Code, Detail string
	}](t, r, status)
	if p.Status != status || p.Code != code || p.Detail == "" || r.header.Get("Content-Type") != "application/problem+json" || r.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("want private problem %d %s, got %v: %s", status, code, r.header, r.body)
	}
}

func (r response) appointment(t *testing.T, status int) scheduler.Appointment {
	t.Helper()
	a := decode[scheduler.Appointment](t, r, status)
	if a.ID == "" || a.Version < 1 || r.header.Get("ETag") != fmt.Sprintf(`"%d"`, a.Version) || r.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("invalid appointment response %v: %s", r.header, r.body)
	}
	if status == 201 && r.header.Get("Location") != appointments+"/"+a.ID {
		t.Fatalf("missing location for %s: %v", a.ID, r.header)
	}
	return a
}
