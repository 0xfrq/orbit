// Package admin serves the private metrics and health endpoints of background
// components. It is intentionally separate from the public API listener.
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/orbit-platform/orbit/internal/platform/observability"
)

// Options configures a private admin server.
type Options struct {
	Addr    string
	Token   string
	Metrics *observability.Metrics
	Ready   func(context.Context) error
}

// Handler returns the admin mux. Metrics require Authorization: Bearer <token>
// when Token is non-empty.
func Handler(opts Options) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if opts.Ready != nil {
			c, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			defer cancel()
			if err := opts.Ready(c); err != nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "not_ready"})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "ready"})
	})
	if opts.Metrics != nil {
		mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
			if opts.Token != "" && strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") != opts.Token {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
				return
			}
			opts.Metrics.Handler().ServeHTTP(w, r)
		})
	}
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Serve runs the admin server until ctx is cancelled. An empty address is a
// no-op.
func Serve(ctx context.Context, opts Options) error {
	if strings.TrimSpace(opts.Addr) == "" {
		return nil
	}
	srv := &http.Server{Addr: opts.Addr, Handler: Handler(opts), ReadHeaderTimeout: 5 * time.Second}
	errc := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown)
	}
}
