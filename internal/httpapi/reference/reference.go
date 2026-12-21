// Package reference serves the workshop API contract and its interactive reader.
package reference

import (
	"embed"
	"net/http"
	"text/template"
	"time"
)

//go:embed docs.html
var docs []byte

//go:embed openapi.yaml.tmpl
var contract embed.FS

var spec = template.Must(template.ParseFS(contract, "openapi.yaml.tmpl"))

// Register exposes the public reference on the same origin as the API.
func Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /docs", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'; font-src 'self' data:; img-src 'self' data: blob:")
		_, _ = w.Write(docs)
	})
	mux.HandleFunc("GET /openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		// The only substitution is the date string. Middleware records write failures.
		_ = spec.Execute(w, exampleDate(time.Now()))
	})
}

// Both 90-minute examples (08:30 and 09:00 UTC) fit Riverside's morning
// shift in GMT and BST. Skip weekends and the demo's Christmas Day closure.
func exampleDate(now time.Time) string {
	day := now.UTC().AddDate(0, 0, 1)
	for day.Weekday() == time.Saturday || day.Weekday() == time.Sunday || (day.Month() == time.December && day.Day() == 25) {
		day = day.AddDate(0, 0, 1)
	}
	return day.Format(time.DateOnly)
}
