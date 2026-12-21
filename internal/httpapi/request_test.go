package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBookingBody(t *testing.T) {
	const move = `{"starts_at":"2030-07-01T11:00:00.000+01:00"}`
	const book = `{"vehicle_id":"v","service_id":"s","dealership_id":"d","starts_at":"2030-07-01T10:00:00Z"}`
	for _, tc := range []struct {
		name, method, body, media string
		status                    int
	}{
		{"create", "POST", book, "application/json", 0},
		{"move with offset", "PATCH", move, "application/json; charset=UTF-8", 0},
		{"missing media", "POST", book, "", 415},
		{"wrong charset", "POST", book, "application/json; charset=latin1", 415},
		{"oversize including whitespace", "POST", book + strings.Repeat(" ", maxBody), "application/json", 413},
		{"duplicate escaped key", "PATCH", `{"starts_at":"a","starts\u005fat":"2030-07-01T10:00:00Z"}`, "application/json", 400},
		{"ambiguous casing", "PATCH", strings.ToUpper(move), "application/json", 400},
		{"extra document", "POST", book + ` null`, "application/json", 400},
		{"invalid utf8", "POST", strings.Replace(book, `"v"`, "\"\xff\"", 1), "application/json", 400},
		{"null field", "PATCH", `{"starts_at":null}`, "application/json", 400},
		{"disallowed move fields", "PATCH", book, "application/json", 400},
		{"missing booking fields", "POST", move, "application/json", 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, "/", strings.NewReader(tc.body))
			r.Header.Set("Content-Type", tc.media)
			booking, p := readBooking(httptest.NewRecorder(), r)
			if tc.status != 0 {
				if p == nil || p.Status != tc.status {
					t.Fatalf("want %d, got %+v", tc.status, p)
				}
				return
			}
			if p != nil || !booking.StartsAt.Equal(time.Date(2030, 7, 1, 10, 0, 0, 0, time.UTC)) {
				t.Fatalf("wrong instant: %v, problem: %+v", booking.StartsAt, p)
			}
			if tc.method == "POST" && (booking.VehicleID != "v" || booking.ServiceID != "s" || booking.DealershipID != "d") {
				t.Fatalf("wrong booking: %+v", booking)
			}
		})
	}
}

func TestRejectTimeNormalization(t *testing.T) {
	for _, start := range []string{
		"2030-07-01T10:00:00", "2030-07-01T9:00:00Z", "2030-02-29T10:00:00Z",
		"2030-07-01T10:00:00+24:00", "2030-07-01T10:00:00-01:60",
		"2030-07-01T10:00:01Z", "2030-07-01T10:00:00.0000000001Z", "2030-07-01T10:00:00,0Z",
	} {
		r := httptest.NewRequest("PATCH", "/", strings.NewReader(`{"starts_at":"`+start+`"}`))
		r.Header.Set("Content-Type", "application/json")
		if _, p := readBooking(httptest.NewRecorder(), r); p == nil || p.Status != 422 {
			t.Errorf("%s: want 422, got %+v", start, p)
		}
	}
}

func TestIfMatchRequiresOneCanonicalVersion(t *testing.T) {
	for _, tc := range []struct {
		values []string
		status int
	}{
		{nil, 428}, {[]string{`"12"`}, 0}, {[]string{`"12"`, `"12"`}, 400},
		{[]string{`"12", "13"`}, 400}, {[]string{`W/"12"`}, 400}, {[]string{`*`}, 400},
		{[]string{`"012"`}, 400}, {[]string{`"+12"`}, 400}, {[]string{`12`}, 400},
	} {
		v, p := ifMatch(http.Header{"If-Match": tc.values})
		if tc.status == 0 && (p != nil || v != 12) || tc.status != 0 && (p == nil || p.Status != tc.status) {
			t.Errorf("%q: got version %d, problem %+v", tc.values, v, p)
		}
	}
}

func TestAvailabilityDoesNotIgnoreInvalidParameters(t *testing.T) {
	const good = "vehicle_id=v&dealership_id=d&service_id=s&date=2030-07-01"
	for _, extra := range []string{"&date=2030-07-02", "&customer_id=x", "&bad=%00%zz"} {
		if _, p := availabilityQuery(good + extra); p == nil || p.Status != 400 {
			t.Errorf("%s: want 400, got %+v", extra, p)
		}
	}
}
