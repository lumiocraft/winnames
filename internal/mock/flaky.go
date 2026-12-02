package mock

import (
	"net/http"
	"strconv"
	"sync/atomic"
)

func rateParam(r *http.Request, def float64) float64 {
	if v := r.URL.Query().Get("rate"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f >= 0 && f <= 1 {
			return f
		}
	}
	return def
}

func newFlaky(o SuiteOptions) *http.ServeMux {
	g := newRNG(o.Seed)
	var counter atomic.Int64
	mux := http.NewServeMux()

	// /flaky?rate=0.2&code=503  fails with the given status at the given rate
	mux.HandleFunc("GET /flaky", func(w http.ResponseWriter, r *http.Request) {
		code := 503
		if v, err := strconv.Atoi(r.URL.Query().Get("code")); err == nil && v >= 400 && v <= 599 {
			code = v
		}
		if g.Float() < rateParam(r, 0.2) {
			if code == 503 || code == 429 {
				w.Header().Set("retry-after", "1")
			}
			apiError(w, code, "injected failure")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	})

	// /flaky/nth?n=5  every 5th request fails with 500, counted across all clients
	mux.HandleFunc("GET /flaky/nth", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		if n < 2 {
			n = 5
		}
		c := counter.Add(1)
		if c%int64(n) == 0 {
			apiError(w, 500, "every "+strconv.Itoa(n)+"th request fails (request "+strconv.FormatInt(c, 10)+")")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "n": c})
	})

	// /flaky/drop?rate=0.2  closes the connection without answering
	mux.HandleFunc("GET /flaky/drop", func(w http.ResponseWriter, r *http.Request) {
		if g.Float() < rateParam(r, 0.2) {
			if h, ok := w.(http.Hijacker); ok {
				if conn, _, err := h.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			panic(http.ErrAbortHandler)
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	})

	// /flaky/truncate?rate=0.2  promises a JSON body and cuts it short
	mux.HandleFunc("GET /flaky/truncate", func(w http.ResponseWriter, r *http.Request) {
		const full = `{"ok":true,"items":[1,2,3,4,5,6,7,8,9,10]}` + "\n"
		w.Header().Set("content-type", "application/json")
		if g.Float() < rateParam(r, 0.2) {
			w.Header().Set("content-length", strconv.Itoa(len(full)))
			w.WriteHeader(200)
			_, _ = w.Write([]byte(full[:20]))
			panic(http.ErrAbortHandler) // ends the connection with the body short
		}
		_, _ = w.Write([]byte(full))
	})

	// /flaky/badjson?rate=0.2  200 with a body that does not parse
	mux.HandleFunc("GET /flaky/badjson", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		if g.Float() < rateParam(r, 0.2) {
			_, _ = w.Write([]byte(`{"ok":true,"items":[1,2,`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"items":[1,2]}` + "\n"))
	})

	mux.HandleFunc("POST /__reset", func(w http.ResponseWriter, r *http.Request) {
		counter.Store(0)
		writeJSON(w, 200, map[string]any{"reset": true})
	})
	return mux
}
