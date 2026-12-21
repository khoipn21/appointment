package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/khoipn21/appointment/internal/scheduler"
)

const maxBody = 16 << 10

var (
	bearer         = regexp.MustCompile(`^(?i:Bearer) +([a-zA-Z0-9._~+/-]+=*)$`)
	idempotencyKey = regexp.MustCompile(`^[!-~]{1,128}$`)
	appointmentID  = regexp.MustCompile(`(?i)^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	// time.Parse alone normalizes some invalid offsets and truncates long fractions.
	startFormat    = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:00(\.0+)?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`)
	invalidJSON    = &problem{400, "invalid_json", "Send one JSON object with only the expected string fields, each specified once."}
	invalidDetails = &problem{422, "invalid_details", "Supply all required IDs and a valid date or RFC 3339 start time with an offset and zero seconds."}
)

func single(h http.Header, name string) string {
	values := h.Values(name)
	if len(values) != 1 {
		return ""
	}
	return values[0]
}

func ifMatch(h http.Header) (int, *problem) {
	if len(h.Values("If-Match")) == 0 {
		return 0, &problem{428, "if_match_required", "Supply the current appointment ETag in If-Match."}
	}
	tag := strings.Trim(single(h, "If-Match"), " \t")
	if len(tag) >= 3 && tag[0] == '"' && tag[len(tag)-1] == '"' {
		digits := tag[1 : len(tag)-1]
		version, err := strconv.Atoi(digits)
		if err == nil && version > 0 && strconv.Itoa(version) == digits {
			return version, nil
		}
	}
	return 0, &problem{400, "invalid_if_match", `If-Match must contain one strong appointment ETag, for example "1".`}
}

func validID(id string) bool {
	return strings.TrimSpace(id) != "" && utf8.ValidString(id) && !strings.ContainsAny(id, "\x00\uFFFD")
}

func availabilityQuery(raw string) (scheduler.Query, *problem) {
	var q scheduler.Query
	values, err := url.ParseQuery(raw)
	fields := map[string]*string{"vehicle_id": &q.VehicleID, "dealership_id": &q.DealershipID, "service_id": &q.ServiceID, "date": &q.Date}
	if err != nil {
		return q, &problem{400, "invalid_query", "Invalid URL query encoding."}
	}
	for name, vals := range values {
		dst := fields[name]
		if dst == nil || len(vals) != 1 {
			return q, &problem{400, "invalid_query", "Use only vehicle_id, dealership_id, service_id and date, once each."}
		}
		*dst = vals[0]
	}
	if _, err := time.Parse(time.DateOnly, q.Date); err != nil || !validID(q.VehicleID) || !validID(q.DealershipID) || !validID(q.ServiceID) {
		return q, invalidDetails
	}
	return q, nil
}

func readBooking(w http.ResponseWriter, r *http.Request) (scheduler.Booking, *problem) {
	var b scheduler.Booking
	media, params, err := mime.ParseMediaType(single(r.Header, "Content-Type"))
	charset, specified := params["charset"]
	if err != nil || media != "application/json" || (specified && !strings.EqualFold(charset, "utf-8")) || len(r.Header.Values("Content-Encoding")) != 0 {
		return b, &problem{415, "unsupported_media_type", "Send uncompressed application/json encoded as UTF-8."}
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var limit *http.MaxBytesError
		switch {
		case errors.As(err, &limit):
			return b, &problem{413, "body_too_large", "Request body exceeds 16 KiB."}
		case errors.Is(err, os.ErrDeadlineExceeded):
			return b, &problem{408, "request_timeout", "Request body read timed out."}
		default:
			return b, invalidJSON
		}
	}
	var start string
	fields := map[string]*string{"starts_at": &start}
	if r.Method == http.MethodPost {
		fields["vehicle_id"] = &b.VehicleID
		fields["dealership_id"] = &b.DealershipID
		fields["service_id"] = &b.ServiceID
	}
	if !decodeFields(body, fields) {
		return b, invalidJSON
	}
	if len(fields) != 0 || !startFormat.MatchString(start) {
		return b, invalidDetails
	}
	if r.Method == http.MethodPost && (!validID(b.VehicleID) || !validID(b.DealershipID) || !validID(b.ServiceID)) {
		return b, invalidDetails
	}
	b.StartsAt, err = time.Parse(time.RFC3339, start)
	if err != nil {
		return b, invalidDetails
	}
	return b, nil
}

// Consume each allowed key once. Decoding into a struct would also accept
// case-insensitive aliases and silently overwrite duplicate fields.
func decodeFields(body []byte, fields map[string]*string) bool {
	if !utf8.Valid(body) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] == nil {
			return false
		}
		tok, err := dec.Token()
		text, ok := tok.(string)
		if err != nil || !ok {
			return false
		}
		*fields[name] = text
		delete(fields, name)
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return false
	}
	_, err := dec.Token()
	return err == io.EOF
}
