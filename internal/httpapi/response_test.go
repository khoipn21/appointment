package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/khoipn21/appointment/internal/scheduler"
)

func TestCatalogRevalidation(t *testing.T) {
	fetch := func(items []scheduler.Service, err error, validators ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/v1/dealerships/d/services", nil)
		for _, v := range validators {
			r.Header.Add("If-None-Match", v)
		}
		w := httptest.NewRecorder()
		catalog(w, r, items, err)
		return w
	}
	first := fetch(nil, nil)
	tag := first.Header().Get("ETag")
	if first.Code != 200 || first.Body.String() != "[]" || tag == "" {
		t.Fatalf("missing empty catalog or validator: %+v", first)
	}
	for _, tc := range []struct {
		values []string
		status int
	}{
		{[]string{tag}, 304}, {[]string{"*"}, 304}, {[]string{`"a,b", W/` + tag}, 304},
		{[]string{`"other"`, ", \tW/" + tag + ", "}, 304},
		{[]string{`"other"`}, 200}, {[]string{tag + `x`}, 200}, {[]string{`*, ` + tag}, 200},
	} {
		w := fetch(nil, nil, tc.values...)
		if w.Code != tc.status || w.Header().Get("ETag") != tag || w.Header().Get("Cache-Control") != "public, no-cache" {
			t.Errorf("%q: want %d with validators, got %+v", tc.values, tc.status, w)
		}
		if tc.status == 304 && w.Body.Len() != 0 {
			t.Errorf("304 had a body: %q", w.Body)
		}
	}
	changed := fetch([]scheduler.Service{{ID: "new"}}, nil, tag)
	if changed.Code != 200 || changed.Header().Get("ETag") == tag {
		t.Fatalf("stale catalog served after change: %+v", changed)
	}
	missing := fetch(nil, scheduler.ErrNotFound, "*")
	if missing.Code != 404 || missing.Header().Get("Cache-Control") != "no-store" || missing.Header().Get("ETag") != "" {
		t.Fatalf("conditional request masked a missing dealer: %+v", missing)
	}
}

func TestPrivateRequestRedaction(t *testing.T) {
	var logs bytes.Buffer
	handler := New(nil, nil, slog.New(slog.NewJSONHandler(&logs, nil)))
	r := httptest.NewRequest("DELETE", "/v1/appointments/private-id?private-query", nil)
	r.Header.Add("Authorization", "Bearer private-token")
	r.Header.Add("Authorization", "Bearer duplicate")
	r.Header.Set("X-Request-ID", "private-caller-value")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != 401 || w.Header().Get("WWW-Authenticate") == "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("bad auth response: %+v", w)
	}
	var event struct {
		ID            string `json:"request_id"`
		Method, Route string
		Status        int
	}
	if err := json.Unmarshal(logs.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if event.ID == "" || event.ID != w.Header().Get("X-Request-ID") || event.Status != 401 || event.Method != "DELETE" || event.Route != "/v1/appointments/{id}" {
		t.Fatalf("missing correlation or wrong route: %s", &logs)
	}
	if strings.Contains(logs.String()+w.Body.String(), "private-") {
		t.Fatal("untrusted identifiers appeared in logs or the error body")
	}
}

func TestFailureRedactsWrappedAndUnexpectedErrors(t *testing.T) {
	for err, status := range map[error]int{
		fmt.Errorf("private-db-details: %w", scheduler.ErrBusy): 503,
		errors.New("private-db-details"):                        500,
	} {
		w := httptest.NewRecorder()
		failure(w, err)
		var p problem
		if w.Code != status || w.Header().Get("Content-Type") != "application/problem+json" || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &p) != nil || p.Status != status || strings.Contains(w.Body.String(), "private-") {
			t.Errorf("unsafe error response: %+v", w)
		}
	}
}
