package mock

import (
	"math"
	"net/http"
	"strconv"
	"time"
)

func msParam(r *http.Request, key string, def, max time.Duration) time.Duration {
	v := r.URL.Query().Get(key)
	if v == "" {
		return def
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return def
	}
	return clampDur(time.Duration(n*float64(time.Millisecond)), max)
}

func newSlow(o SuiteOptions) *http.ServeMux {
	g := newRNG(o.Seed)
	mux := http.NewServeMux()
	done := func(w http.ResponseWriter, d time.Duration) {
		w.Header().Set("x-delay-ms", strconv.FormatInt(d.Milliseconds(), 10))
		writeJSON(w, 200, map[string]any{"delay_ms": d.Milliseconds()})
	}

	// /slow?ms=200  fixed delay
	mux.HandleFunc("GET /slow", func(w http.ResponseWriter, r *http.Request) {
		d := msParam(r, "ms", 100*time.Millisecond, o.MaxDelay)
		if sleepCtx(r, d) {
			done(w, d)
		}
	})

	// /slow/jitter?min=50&max=300  uniform delay
	mux.HandleFunc("GET /slow/jitter", func(w http.ResponseWriter, r *http.Request) {
		lo := msParam(r, "min", 50*time.Millisecond, o.MaxDelay)
		hi := msParam(r, "max", 300*time.Millisecond, o.MaxDelay)
		if hi < lo {
			lo, hi = hi, lo
		}
		d := lo + time.Duration(g.Float()*float64(hi-lo))
		if sleepCtx(r, d) {
			done(w, d)
		}
	})

	// /slow/longtail?p50=20&p99=800  log-normal delay: most fast, a few very slow
	mux.HandleFunc("GET /slow/longtail", func(w http.ResponseWriter, r *http.Request) {
		p50 := float64(msParam(r, "p50", 20*time.Millisecond, o.MaxDelay)) / float64(time.Millisecond)
		p99 := float64(msParam(r, "p99", 800*time.Millisecond, o.MaxDelay)) / float64(time.Millisecond)
		if p50 < 1 {
			p50 = 1
		}
		if p99 < p50 {
			p99 = p50
		}
		// log-normal: median = p50, 99th percentile = p50*exp(2.326*sigma)
		sigma := math.Log(p99/p50) / 2.326
		ms := p50 * math.Exp(sigma*g.Norm())
		d := clampDur(time.Duration(ms*float64(time.Millisecond)), o.MaxDelay)
		if sleepCtx(r, d) {
			done(w, d)
		}
	})

	// /slow/stream?chunks=5&ms=100  chunked response, one chunk every ms
	mux.HandleFunc("GET /slow/stream", func(w http.ResponseWriter, r *http.Request) {
		chunks, _ := strconv.Atoi(r.URL.Query().Get("chunks"))
		if chunks < 1 || chunks > 100 {
			chunks = 5
		}
		gap := msParam(r, "ms", 100*time.Millisecond, 5*time.Second)
		w.Header().Set("content-type", "text/plain")
		fl, _ := w.(http.Flusher)
		for i := 1; i <= chunks; i++ {
			if !sleepCtx(r, gap) {
				return
			}
			_, _ = w.Write([]byte("chunk " + strconv.Itoa(i) + "\n"))
			if fl != nil {
				fl.Flush()
			}
		}
	})

	// /slow/body?bytes=100000&bps=50000  a body sent at a limited rate (slow download)
	mux.HandleFunc("GET /slow/body", func(w http.ResponseWriter, r *http.Request) {
		total, _ := strconv.Atoi(r.URL.Query().Get("bytes"))
		bps, _ := strconv.Atoi(r.URL.Query().Get("bps"))
		if total < 1 || total > 50<<20 {
			total = 100000
		}
		if bps < 1 {
			bps = 50000
		}
		w.Header().Set("content-type", "application/octet-stream")
		w.Header().Set("content-length", strconv.Itoa(total))
		fl, _ := w.(http.Flusher)
		const tick = 20 * time.Millisecond
		step := bps * int(tick/time.Millisecond) / 1000
		if step < 1 {
			step = 1
		}
		buf := make([]byte, step)
		for sent := 0; sent < total; {
			n := step
			if total-sent < n {
				n = total - sent
			}
			if _, err := w.Write(buf[:n]); err != nil {
				return
			}
			if fl != nil {
				fl.Flush()
			}
			sent += n
			if sent < total && !sleepCtx(r, tick) {
				return
			}
		}
	})

	// /slow/hang  never answers until the client gives up (or MaxDelay), to test timeouts
	mux.HandleFunc("GET /slow/hang", func(w http.ResponseWriter, r *http.Request) {
		if sleepCtx(r, o.MaxDelay) {
			apiError(w, 504, "hang ended")
		}
	})
	return mux
}
