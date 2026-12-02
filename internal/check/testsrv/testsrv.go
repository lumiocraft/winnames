// Package testsrv is the target for the check module's tests: one handler with
// deliberate weaknesses (Vulnerable) and one hardened twin (Clean). Every check
// in the catalogue has a route here that triggers it and a route that must not.
// It is test support only: nothing in the binary starts it, and it is
// separate from the mock used by the load tests. The "vulnerabilities" are
// just headers, texts and status codes. Nothing here can hurt a machine.
package testsrv

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
)

// Vulnerable returns a handler that triggers the header, cookie, CORS, error,
// exposure, redirect, auth and size checks.
func Vulnerable() http.Handler {
	mux := http.NewServeMux()
	var mu sync.Mutex
	_ = &mu
	// A page with no security headers, version banners and loose cookies.
	page := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "Apache/2.4.49 (Unix)")
		w.Header().Set("X-Powered-By", "PHP/7.4.3")
		http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "s3cr3t-value-1234567890", Path: "/", Domain: "localhost"})
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src * 'unsafe-inline'")
		fmt.Fprint(w, "<html><body>vulnerable test page</body></html>")
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/":
			if r.Method == http.MethodTrace {
				w.Header().Set("Content-Type", "message/http")
				fmt.Fprintf(w, "TRACE / HTTP/1.1\r\n")
				for k, v := range r.Header {
					fmt.Fprintf(w, "%s: %s\r\n", k, strings.Join(v, ","))
				}
				return
			}
			if r.Method == http.MethodOptions {
				w.Header().Set("Allow", "GET, HEAD, PUT, DELETE, TRACE, OPTIONS")
				if o := r.Header.Get("Origin"); o != "" {
					cors(w, r)
				}
				return
			}
			if hdrBytes(r) > 8<<10 {
				http.Error(w, "boom", 500)
				return
			}
			if o := r.Header.Get("Origin"); o != "" {
				cors(w, r)
			}
			page(w, r)
		case r.URL.Path == "/files/":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<html><head><title>Index of /files/</title></head><body><h1>Index of /files/</h1></body></html>")
		case r.URL.Path == "/robots.txt":
			w.Header().Set("Content-Type", "text/plain")
			scheme := "http"
			if r.TLS != nil {
				scheme = "https"
			}
			fmt.Fprintf(w, "User-agent: *\nDisallow: /admin\nDisallow: /backup\nSitemap: %s://%s/sitemap.xml\n", scheme, r.Host)
		case r.URL.Path == "/.git/HEAD":
			fmt.Fprint(w, "ref: refs/heads/main\n")
		case r.URL.Path == "/.env":
			fmt.Fprint(w, "DB_PASSWORD=hunter2hunter2\nAPI_KEY=abc\n")
		case r.URL.Path == "/server-status":
			fmt.Fprint(w, "<h1>Apache Server Status for localhost</h1>")
		default:
			// Verbose error page: a stack trace and a SQL error.
			w.WriteHeader(404)
			fmt.Fprint(w, "Traceback (most recent call last):\n  File \"/usr/lib/python3/site-packages/app.py\", line 41\nmysql.connector.Error: You have an error in your SQL syntax near 'x'\n")
		}
	})
	mux.HandleFunc("/api", func(w http.ResponseWriter, r *http.Request) {
		if o := r.Header.Get("Origin"); o != "" {
			cors(w, r)
		}
		if r.Method == http.MethodPost {
			io.Copy(io.Discard, r.Body)
		}
		fmt.Fprint(w, `{"ok":true}`)
	})
	mux.HandleFunc("/go", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Query().Get("next"), http.StatusFound)
	})
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Form.Get("user") == "alice" {
			w.WriteHeader(401)
			fmt.Fprint(w, "wrong password")
			return
		}
		w.WriteHeader(401)
		fmt.Fprint(w, "no such user")
	})
	return mux
}

func hdrBytes(r *http.Request) int {
	n := 0
	for k, v := range r.Header {
		for _, x := range v {
			n += len(k) + len(x)
		}
	}
	return n
}

// cors reflects any Origin with credentials, accepts null, and never sets Vary.
func cors(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
	w.Header().Set("Access-Control-Allow-Credentials", "true")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE")
}

// Clean returns the hardened twin. No check may report a finding against it.
func Clean() http.Handler {
	mux := http.NewServeMux()
	secure := func(w http.ResponseWriter) {
		h := w.Header()
		h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Permissions-Policy", "geolocation=()")
		h.Set("Cache-Control", "no-store")
		h.Set("RateLimit-Limit", "100")
	}
	var mu sync.Mutex
	hits := 0
	fails := 0
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		secure(w)
		if r.Method == http.MethodTrace || r.Method == http.MethodOptions && r.Header.Get("Origin") == "" {
			if r.Method == http.MethodTrace {
				w.Header().Set("Allow", "GET, HEAD, POST")
				http.Error(w, "method not allowed", 405)
				return
			}
			w.Header().Set("Allow", "GET, HEAD, POST, OPTIONS")
			return
		}
		if r.URL.Path != "/" {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(404)
			fmt.Fprint(w, "not found")
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "__Host-session", Value: "v", Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<html><body>clean test page</body></html>")
	})
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		secure(w)
		w.Header().Set("Content-Type", "text/plain")
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		fmt.Fprintf(w, "User-agent: *\nDisallow:\nSitemap: %s://%s/sitemap.xml\n", scheme, r.Host)
	})
	mux.HandleFunc("/sitemap.xml", func(w http.ResponseWriter, r *http.Request) {
		secure(w)
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"></urlset>`)
	})
	mux.HandleFunc("/api", func(w http.ResponseWriter, r *http.Request) {
		secure(w)
		mu.Lock()
		hits++
		n := hits
		mu.Unlock()
		w.Header().Set("RateLimit-Limit", "20")
		w.Header().Set("Vary", "Origin")
		if o := r.Header.Get("Origin"); o == "https://app.example.test" {
			w.Header().Set("Access-Control-Allow-Origin", o)
		}
		if n > 20 {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(429)
			return
		}
		if r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				http.Error(w, "too large", http.StatusRequestEntityTooLarge)
				return
			}
		}
		fmt.Fprint(w, `{"ok":true}`)
	})
	mux.HandleFunc("/go", func(w http.ResponseWriter, r *http.Request) {
		secure(w)
		n := r.URL.Query().Get("next")
		if !strings.HasPrefix(n, "/") || strings.HasPrefix(n, "//") || strings.Contains(n, `\`) {
			n = "/"
		}
		http.Redirect(w, r, n, http.StatusFound)
	})
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		secure(w)
		mu.Lock()
		fails++
		n := fails
		mu.Unlock()
		if n > 5 {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(429)
			fmt.Fprint(w, "too many attempts")
			return
		}
		w.WriteHeader(401)
		fmt.Fprint(w, "invalid credentials")
	})
	return mux
}

// PlainHTTP answers every request with a redirect to the https site (the
// good case) or with a page (the bad case).
func PlainHTTP(httpsBase string, redirect bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if redirect {
			http.Redirect(w, r, httpsBase+r.URL.RequestURI(), http.StatusMovedPermanently)
			return
		}
		fmt.Fprint(w, "<html>served over plain http</html>")
	})
}
