package httpapi

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

const requestTimeout = 5 * time.Second

type observedResponse struct {
	http.ResponseWriter
	status      int
	writeFailed bool
}

func (w *observedResponse) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *observedResponse) Write(body []byte) (int, error) {
	n, err := w.ResponseWriter.Write(body)
	if err != nil {
		w.writeFailed = true
	}
	return n, err
}

func instrument(next http.Handler, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ctx, cancel := context.WithDeadline(r.Context(), start.Add(requestTimeout))
		defer cancel()
		r = r.WithContext(ctx)
		id := rand.Text()
		w.Header().Set("X-Request-ID", id)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		out := &observedResponse{ResponseWriter: w, status: http.StatusOK}

		// A context deadline alone cannot interrupt a blocked request body read.
		var err error
		if r.ContentLength != 0 {
			deadline, _ := ctx.Deadline()
			err = http.NewResponseController(w).SetReadDeadline(deadline)
		}
		if err != nil && !errors.Is(err, http.ErrNotSupported) {
			internal.write(out)
		} else {
			next.ServeHTTP(out, r)
		}

		route := r.Pattern
		if _, path, ok := strings.Cut(route, " "); ok {
			route = path
		}
		// A mux-generated redirect may carry a concrete target instead of a pattern.
		if route == "" || (out.status >= 300 && out.status < 400 && out.status != http.StatusNotModified) {
			route = "unmatched"
		}
		level := slog.LevelInfo
		if out.status >= 500 || out.writeFailed {
			level = slog.LevelError
		}
		logger.LogAttrs(ctx, level, "http request",
			slog.String("request_id", id), slog.String("method", r.Method), slog.String("route", route),
			slog.Int("status", out.status), slog.Duration("duration", time.Since(start)), slog.Bool("write_failed", out.writeFailed))
	})
}
