package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/khoipn21/appointment/internal/scheduler"
)

type problem struct {
	Status int    `json:"status"`
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

var (
	unauthorized = problem{401, "unauthorized", "Supply a valid bearer token."}
	notFound     = problem{404, "not_found", "Resource not found."}
	unavailable  = problem{503, "service_unavailable", "The diary is temporarily unavailable. Retry later."}
	internal     = problem{500, "internal_error", "The request could not be completed."}
)

func (p problem) write(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Type", "application/problem+json")
	if p.Status == http.StatusUnauthorized {
		h.Set("WWW-Authenticate", `Bearer realm="appointments"`)
	}
	w.WriteHeader(p.Status)
	// All fields are strings or integers. The request logger records write failures.
	_ = json.NewEncoder(w).Encode(struct {
		problem
		Title string `json:"title"`
	}{p, http.StatusText(p.Status)})
}

func failure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, scheduler.ErrUnauthorized):
		unauthorized.write(w)
	case errors.Is(err, scheduler.ErrNotFound):
		notFound.write(w)
	case errors.Is(err, scheduler.ErrInvalid):
		problem{422, "invalid_details", "Check the vehicle, dealership, service, date and scheduling rules."}.write(w)
	case errors.Is(err, scheduler.ErrUnavailable):
		problem{409, "slot_unavailable", "The vehicle or workshop is no longer available for this time."}.write(w)
	case errors.Is(err, scheduler.ErrKeyReuse):
		problem{409, "idempotency_key_reused", "This key was used for a different booking request."}.write(w)
	case errors.Is(err, scheduler.ErrNotChangeable):
		problem{409, "not_changeable", "A cancelled or started appointment cannot be changed."}.write(w)
	case errors.Is(err, scheduler.ErrStale):
		problem{412, "stale_version", "Fetch the latest appointment before making changes."}.write(w)
	case errors.Is(err, scheduler.ErrBusy), errors.Is(err, context.DeadlineExceeded):
		unavailable.write(w)
	default:
		internal.write(w)
	}
}

func writeJSON(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func encodeList[T any](w http.ResponseWriter, items []T, err error) []byte {
	if err != nil {
		failure(w, err)
		return nil
	}
	if items == nil {
		return []byte("[]")
	}
	body, err := json.Marshal(items)
	if err != nil {
		internal.write(w)
		return nil
	}
	return body
}

func list[T any](w http.ResponseWriter, items []T, err error) {
	if body := encodeList(w, items, err); body != nil {
		writeJSON(w, http.StatusOK, body)
	}
}

func appointment(w http.ResponseWriter, status int, item scheduler.Appointment, err error) {
	if err != nil {
		failure(w, err)
		return
	}
	body, err := json.Marshal(item)
	if err != nil {
		internal.write(w)
		return
	}
	if status == http.StatusCreated {
		w.Header().Set("Location", "/v1/appointments/"+item.ID)
	}
	w.Header().Set("ETag", `"`+strconv.Itoa(item.Version)+`"`)
	writeJSON(w, status, body)
}

func catalog[T any](w http.ResponseWriter, r *http.Request, items []T, err error) {
	body := encodeList(w, items, err)
	if body == nil {
		return
	}
	tag := fmt.Sprintf(`"%x"`, sha256.Sum256(body))
	w.Header().Set("Cache-Control", "public, no-cache")
	w.Header().Set("ETag", tag)
	if matches(r.Header.Values("If-None-Match"), tag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, http.StatusOK, body)
}

// If-None-Match uses weak comparison. Commas inside opaque tags aren't
// separators; ignore a malformed condition rather than returning a false 304.
func matches(values []string, tag string) bool {
	if len(values) == 1 && strings.Trim(values[0], " \t") == "*" {
		return true
	}
	found := false
	for _, s := range values {
		for {
			s = strings.TrimLeft(s, " \t,")
			if s == "" {
				break
			}
			s = strings.TrimPrefix(s, "W/")
			if len(s) < 2 || s[0] != '"' {
				return false
			}
			end := 1
			for end < len(s) && s[end] != '"' {
				if s[end] < '!' || s[end] == 0x7f {
					return false
				}
				end++
			}
			if end == len(s) {
				return false
			}
			found = found || s[:end+1] == tag
			s = strings.TrimLeft(s[end+1:], " \t")
			if len(s) != 0 && s[0] != ',' {
				return false
			}
		}
	}
	return found
}
