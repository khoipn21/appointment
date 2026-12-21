//go:build integration

package integration_test

import (
	"bytes"
	"slices"
	"testing"

	"github.com/khoipn21/appointment/internal/scheduler"
)

func TestPublicCatalogReflectsDealerOfferings(t *testing.T) {
	w := openWorkshop(t)
	dealers := decode[[]scheduler.Dealership](t, w.get("", "/v1/dealerships"), 200)
	if !slices.Contains(dealers, scheduler.Dealership{ID: "riverside", Name: "Riverside Motors", TimeZone: "Europe/London"}) ||
		!slices.Contains(dealers, scheduler.Dealership{ID: "harbour", Name: "Harbour Auto", TimeZone: "Europe/Paris"}) {
		t.Fatalf("missing dealer or time zone: %+v", dealers)
	}
	const path = "/v1/dealerships/harbour/services"
	catalog := w.get("", path)
	services := decode[[]scheduler.Service](t, catalog, 200)
	if len(services) != 1 || services[0].ID != "routine" || services[0].DurationMinutes != 60 {
		t.Fatalf("wrong services at Harbour: %+v", services)
	}
	conditional := func() response {
		r := w.request("GET", path, "", nil)
		r.Header.Set("If-None-Match", catalog.header.Get("ETag"))
		return w.send(r)
	}
	conditional().expect(t, 304)
	w.exec(`UPDATE services SET duration_minutes = 75 WHERE id = 'routine'`)
	changed := conditional()
	services = decode[[]scheduler.Service](t, changed, 200)
	if len(services) != 1 || services[0].DurationMinutes != 75 || changed.header.Get("ETag") == catalog.header.Get("ETag") {
		t.Fatalf("stale service duration or validator: %s", changed.body)
	}
	w.exec(`INSERT INTO dealerships VALUES ('empty', 'New workshop', 'Europe/London')`)
	if items := decode[[]scheduler.Service](t, w.get("", "/v1/dealerships/empty/services"), 200); items == nil || len(items) != 0 {
		t.Fatalf("expected empty service list, got %#v", items)
	}
	w.get("", "/v1/dealerships/unknown/services").problem(t, 404, "not_found")
	wrongDealer := ev("alex-ev", monday(9, 0))
	wrongDealer.DealershipID = "harbour"
	w.availability(alex, wrongDealer, "2030-01-07").problem(t, 404, "not_found")
	w.send(w.book(alex, "wrong-dealer", wrongDealer)).problem(t, 404, "not_found")
}

func TestCustomerIsolationPrecedesVersionAndStatus(t *testing.T) {
	w := openWorkshop(t)
	for _, token := range []string{"", "unknown"} {
		w.get(token, "/v1/vehicles").problem(t, 401, "unauthorized")
	}
	vehicles := decode[[]scheduler.Vehicle](t, w.get(sam, "/v1/vehicles"), 200)
	if len(vehicles) != 1 || vehicles[0].ID != "sam-ev" {
		t.Fatalf("Sam's vehicles: %+v", vehicles)
	}
	b := ev("alex-ev", monday(9, 0))
	created := w.send(w.book(alex, "private", b)).appointment(t, 201)
	w.send(w.cancel(alex, created.ID, `"1"`)).appointment(t, 200)
	if items := decode[[]scheduler.Appointment](t, w.get(sam, appointments), 200); items == nil || len(items) != 0 {
		t.Fatalf("Sam's appointments: %#v", items)
	}
	const missing = "00000000-0000-4000-8000-000000000000"
	unknown := w.get(sam, appointments+"/"+missing)
	unknown.problem(t, 404, "not_found")
	for _, r := range []response{
		w.get(sam, appointments+"/"+created.ID),
		w.send(w.move(sam, created.ID, `"1"`, monday(10, 0))),
		w.send(w.cancel(sam, created.ID, `"2"`)),
		w.availability(sam, b, "2030-01-07"),
		w.send(w.book(sam, "foreign", b)),
	} {
		r.problem(t, 404, "not_found")
		if !bytes.Equal(r.body, unknown.body) {
			t.Fatalf("foreign and unknown responses differ: %s vs %s", r.body, unknown.body)
		}
	}
	w.counts(1, 2)
}

func TestVehicleOwnershipIsRecheckedAfterSearch(t *testing.T) {
	w := openWorkshop(t)
	b := ev("alex-ev", monday(9, 0))
	w.requireSlot(alex, b, true)
	w.exec(`UPDATE vehicles SET customer_id = 'sam' WHERE id = 'alex-ev'`)
	w.send(w.book(alex, "stale", b)).problem(t, 404, "not_found")
	w.availability(alex, b, "2030-01-07").problem(t, 404, "not_found")
	if a := w.send(w.book(sam, "new-owner", b)).appointment(t, 201); a.CustomerID != "sam" || a.VehicleID != b.VehicleID {
		t.Fatalf("booking not attributed to the new owner: %+v", a)
	}
	w.counts(1, 1)
}

func TestDatabaseOutageDoesNotMasqueradeAsBadCredentials(t *testing.T) {
	w := openWorkshop(t)
	w.get("", "/readyz").expect(t, 200)
	w.db.Close()
	w.get("", "/healthz").expect(t, 200)
	w.get("", "/readyz").problem(t, 503, "service_unavailable")
	w.get(alex, appointments).problem(t, 503, "service_unavailable")
}
