// Package httpapi exposes the workshop diary over HTTP.
package httpapi

import (
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/khoipn21/appointment/internal/httpapi/reference"
	"github.com/khoipn21/appointment/internal/scheduler"
)

type api struct{ store *scheduler.Store }

func New(store *scheduler.Store, pool *pgxpool.Pool, logger *slog.Logger) http.Handler {
	a := api{store}
	mux := http.NewServeMux()
	reference.Register(mux)
	get := func(path string, serve http.HandlerFunc) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if readOnly(w, r) {
				serve(w, r)
			}
		})
	}
	get("/healthz", healthy)
	get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := pool.Ping(r.Context()); err != nil {
			unavailable.write(w)
			return
		}
		healthy(w, r)
	})
	get("/v1/dealerships", func(w http.ResponseWriter, r *http.Request) {
		dealers, err := store.Dealerships(r.Context())
		catalog(w, r, dealers, err)
	})
	get("/v1/dealerships/{id}/services", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !validID(id) {
			notFound.write(w)
			return
		}
		services, err := store.Services(r.Context(), id)
		catalog(w, r, services, err)
	})

	mux.HandleFunc("/v1/vehicles", a.private(a.vehicles))
	mux.HandleFunc("/v1/availability", a.private(a.availability))
	mux.HandleFunc("/v1/appointments", a.private(a.appointments))
	mux.HandleFunc("/v1/appointments/{id}", a.private(a.appointment))
	missing := a.private(func(w http.ResponseWriter, _ *http.Request, _ string) { notFound.write(w) })
	mux.HandleFunc("/v1", missing)
	mux.HandleFunc("/v1/", missing)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { notFound.write(w) })
	return instrument(mux, logger)
}

func healthy(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, []byte(`{"status":"ok"}`))
}

func (a api) private(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := bearer.FindStringSubmatch(single(r.Header, "Authorization"))
		if token == nil {
			unauthorized.write(w)
			return
		}
		customer, err := a.store.Authenticate(r.Context(), token[1])
		if err != nil {
			failure(w, err)
			return
		}
		next(w, r, customer)
	}
}

func (a api) vehicles(w http.ResponseWriter, r *http.Request, customer string) {
	if !readOnly(w, r) {
		return
	}
	vehicles, err := a.store.Vehicles(r.Context(), customer)
	list(w, vehicles, err)
}

func (a api) availability(w http.ResponseWriter, r *http.Request, customer string) {
	if !readOnly(w, r) {
		return
	}
	q, p := availabilityQuery(r.URL.RawQuery)
	if p != nil {
		p.write(w)
		return
	}
	slots, err := a.store.Availability(r.Context(), customer, q)
	list(w, slots, err)
}

func (a api) appointments(w http.ResponseWriter, r *http.Request, customer string) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		items, err := a.store.Appointments(r.Context(), customer)
		list(w, items, err)
	case http.MethodPost:
		key := single(r.Header, "Idempotency-Key")
		if !scheduler.ValidIdempotencyKey(key) {
			problem{400, "invalid_idempotency_key", "Supply one Idempotency-Key of 1–128 visible ASCII characters without spaces."}.write(w)
			return
		}
		booking, p := readBooking(w, r)
		if p != nil {
			p.write(w)
			return
		}
		item, replay, err := a.store.Book(r.Context(), customer, key, booking)
		status := http.StatusCreated
		if replay {
			status = http.StatusOK
		}
		appointment(w, status, item, err)
	default:
		methodNotAllowed(w, "GET, HEAD, POST")
	}
}

func (a api) appointment(w http.ResponseWriter, r *http.Request, customer string) {
	id := r.PathValue("id")
	if !appointmentID.MatchString(id) {
		notFound.write(w)
		return
	}
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		item, err := a.store.Appointment(ctx, customer, id)
		appointment(w, http.StatusOK, item, err)
	case http.MethodPatch, http.MethodDelete:
		version, p := ifMatch(r.Header)
		if p != nil {
			p.write(w)
			return
		}
		if r.Method == http.MethodDelete {
			if r.ContentLength != 0 {
				problem{400, "unexpected_body", "Cancellation does not accept a request body."}.write(w)
				return
			}
			item, err := a.store.Cancel(ctx, customer, id, version)
			appointment(w, http.StatusOK, item, err)
			return
		}
		move, p := readBooking(w, r)
		if p != nil {
			p.write(w)
			return
		}
		item, err := a.store.Reschedule(ctx, customer, id, version, move.StartsAt)
		appointment(w, http.StatusOK, item, err)
	default:
		methodNotAllowed(w, "GET, HEAD, PATCH, DELETE")
	}
}

func readOnly(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	methodNotAllowed(w, "GET, HEAD")
	return false
}

func methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	problem{405, "method_not_allowed", "This method is not supported for the requested resource."}.write(w)
}
