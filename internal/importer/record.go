package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/lumiocraft/classload/internal/safety"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// RecordOptions configures the recorder.
type RecordOptions struct {
	Listen      string // loopback host:port to listen on, e.g. 127.0.0.1:8899
	Target      string // origin to forward to, e.g. http://localhost:3000
	ConfirmHost string // must equal the target host:port when the target is not loopback
	MaxBody     int    // bytes of each body kept in the HAR (default 1 MiB)
}

// Recorder is a loopback reverse proxy that writes what passes through as a
// HAR. It forwards to one target only and never follows redirects.
type Recorder struct {
	opt     RecordOptions
	target  *url.URL
	mu      sync.Mutex
	entries []harRecEntry
	ln      net.Listener
	srv     *http.Server
}

type harRecEntry struct {
	Started  string      `json:"startedDateTime"`
	Time     float64     `json:"time"`
	Request  harRecReq   `json:"request"`
	Response harRecResp  `json:"response"`
	Cache    struct{}    `json:"cache"`
	Timings  harRecTimes `json:"timings"`
}
type harRecTimes struct {
	Send    int     `json:"send"`
	Wait    float64 `json:"wait"`
	Receive int     `json:"receive"`
}
type harNV struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}
type harRecReq struct {
	Method      string  `json:"method"`
	URL         string  `json:"url"`
	HTTPVersion string  `json:"httpVersion"`
	Headers     []harNV `json:"headers"`
	QueryString []harNV `json:"queryString"`
	PostData    *struct {
		MimeType string `json:"mimeType"`
		Text     string `json:"text"`
	} `json:"postData,omitempty"`
	HeadersSize int     `json:"headersSize"`
	BodySize    int     `json:"bodySize"`
	Cookies     []harNV `json:"cookies"`
}
type harRecResp struct {
	Status      int     `json:"status"`
	StatusText  string  `json:"statusText"`
	HTTPVersion string  `json:"httpVersion"`
	Headers     []harNV `json:"headers"`
	Cookies     []harNV `json:"cookies"`
	Content     struct {
		Size     int    `json:"size"`
		MimeType string `json:"mimeType"`
		Text     string `json:"text,omitempty"`
	} `json:"content"`
	RedirectURL string `json:"redirectURL"`
	HeadersSize int    `json:"headersSize"`
	BodySize    int    `json:"bodySize"`
}

// NewRecorder checks the options. It refuses a non-loopback listen address,
// an excluded target, and a remote target that was not confirmed.
func NewRecorder(opt RecordOptions) (*Recorder, error) {
	host, _, err := net.SplitHostPort(opt.Listen)
	if err != nil {
		return nil, fmt.Errorf("listen address %q must be host:port", opt.Listen)
	}
	if !IsLoopbackHost(host) {
		return nil, fmt.Errorf("the recorder only listens on a loopback address (127.0.0.1, ::1 or localhost), not %q", host)
	}
	t, err := url.Parse(opt.Target)
	if err != nil || t.Host == "" || (t.Scheme != "http" && t.Scheme != "https") || t.Path != "" && t.Path != "/" {
		return nil, fmt.Errorf("target %q must be an origin such as http://localhost:3000", opt.Target)
	}
	if IsExcludedHost(t.Hostname()) {
		return nil, &ExcludedError{Host: t.Hostname()}
	}
	if !IsLoopbackHost(t.Hostname()) && !strings.EqualFold(opt.ConfirmHost, t.Host) {
		return nil, fmt.Errorf("target %s is not local. Confirm that you own it by passing its host:port (%s) as the confirmation", t.Host, t.Host)
	}
	if opt.MaxBody <= 0 {
		opt.MaxBody = 1 << 20
	}
	return &Recorder{opt: opt, target: &url.URL{Scheme: t.Scheme, Host: t.Host}}, nil
}

func redactHeaders(h http.Header, skip ...string) []harNV {
	var out []harNV
	for k, vs := range h {
		lk := strings.ToLower(k)
		for _, v := range vs {
			switch lk {
			case "authorization", "proxy-authorization":
				if f := strings.SplitN(strings.TrimSpace(v), " ", 2); len(f) == 2 {
					v = f[0] + " REDACTED"
				} else {
					v = "REDACTED"
				}
			case "cookie", "set-cookie", "x-api-key", "x-auth-token":
				v = "REDACTED"
			}
			out = append(out, harNV{k, v})
		}
	}
	return out
}

// Start begins listening. Addr reports the bound address.
func (r *Recorder) Start() error {
	ln, err := net.Listen("tcp", r.opt.Listen)
	if err != nil {
		return err
	}
	r.ln = ln
	// No proxy from the environment, and every connection goes through the same
	// resolved-address blocklist check as a load run.
	tr := &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: 10 * time.Second, Control: safety.DialControl(safety.Options{})}).DialContext}
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Timeout: 60 * time.Second}
	r.srv = &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		started := time.Now()
		reqBody, _ := io.ReadAll(io.LimitReader(req.Body, 32<<20))
		full := *r.target
		full.Path, full.RawQuery = req.URL.Path, req.URL.RawQuery
		out, err := http.NewRequestWithContext(req.Context(), req.Method, full.String(), bytes.NewReader(reqBody))
		if err != nil {
			http.Error(w, "bad request", 400)
			return
		}
		out.Header = req.Header.Clone()
		out.Header.Del("Accept-Encoding")
		out.Header.Del("Proxy-Connection")
		resp, err := client.Do(out)
		if err != nil {
			http.Error(w, "recorder: upstream error: "+err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		for k, vs := range resp.Header {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		w.Write(body)
		e := harRecEntry{Started: started.UTC().Format(time.RFC3339Nano), Time: float64(time.Since(started).Microseconds()) / 1000}
		e.Timings.Wait = e.Time
		e.Request = harRecReq{Method: req.Method, URL: full.String(), HTTPVersion: "HTTP/1.1", Headers: redactHeaders(req.Header), Cookies: []harNV{}, HeadersSize: -1, BodySize: len(reqBody)}
		for k, vs := range full.Query() {
			for _, v := range vs {
				e.Request.QueryString = append(e.Request.QueryString, harNV{k, v})
			}
		}
		if e.Request.QueryString == nil {
			e.Request.QueryString = []harNV{}
		}
		if len(reqBody) > 0 {
			t := string(reqBody)
			if len(t) > r.opt.MaxBody {
				t = t[:r.opt.MaxBody]
			}
			e.Request.PostData = &struct {
				MimeType string `json:"mimeType"`
				Text     string `json:"text"`
			}{req.Header.Get("Content-Type"), t}
		}
		e.Response = harRecResp{Status: resp.StatusCode, StatusText: http.StatusText(resp.StatusCode), HTTPVersion: "HTTP/1.1", Headers: redactHeaders(resp.Header), Cookies: []harNV{}, HeadersSize: -1, BodySize: len(body), RedirectURL: resp.Header.Get("Location")}
		e.Response.Content.Size = len(body)
		e.Response.Content.MimeType = resp.Header.Get("Content-Type")
		if len(body) <= r.opt.MaxBody && !strings.HasPrefix(e.Response.Content.MimeType, "image/") {
			e.Response.Content.Text = string(body)
		}
		r.mu.Lock()
		r.entries = append(r.entries, e)
		r.mu.Unlock()
	})}
	go r.srv.Serve(ln)
	return nil
}

// Addr is the address the proxy listens on.
func (r *Recorder) Addr() string {
	if r.ln == nil {
		return ""
	}
	return r.ln.Addr().String()
}

// Stop shuts the proxy down and returns the recording as HAR JSON.
func (r *Recorder) Stop(ctx context.Context) ([]byte, error) {
	if r.srv == nil {
		return nil, errors.New("recorder was not started")
	}
	if err := r.srv.Shutdown(ctx); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	doc := map[string]any{"log": map[string]any{"version": "1.2", "creator": map[string]string{"name": "classload recorder", "version": "0.1"}, "entries": append([]harRecEntry{}, r.entries...)}}
	return json.MarshalIndent(doc, "", "  ")
}
