package main

import (
	"net/http"
	"strings"
	"time"

	"github.com/rs/zerolog"
)

type errorLogResponse struct {
	http.ResponseWriter
	status int
	detail string
}

func (w *errorLogResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *errorLogResponse) WriteHeader(status int) {
	if status >= 200 && w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *errorLogResponse) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if w.status >= 400 && strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") && len(w.detail) < 512 {
		w.detail += string(data[:min(len(data), 512-len(w.detail))])
	}
	return w.ResponseWriter.Write(data)
}

// Record failed requests at the normal log level. Avoid raw queries, which may
// contain stream credentials, and keep successful long polls out of the logs.
func logHTTPFailures(next http.Handler, logger zerolog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		response := &errorLogResponse{ResponseWriter: w}
		next.ServeHTTP(response, r)
		if response.status < 400 {
			return
		}
		event := logger.Warn().Str("method", r.Method).Str("path", r.URL.Path).
			Int("status", response.status).Dur("duration", time.Since(started))
		for _, key := range []string{"directory", "mpd_server", "client_id"} {
			if value := r.URL.Query().Get(key); value != "" {
				event.Str(key, value)
			}
		}
		if response.detail != "" {
			event.Str("response", strings.TrimSpace(response.detail))
		}
		event.Msg("HTTP request failed")
	})
}
