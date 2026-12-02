package ci

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// VerdictText is a one-message summary for chat webhooks and logs.
func VerdictText(s *Summary, res []Result, fnd []Finding) string {
	bad := 0
	var lines []string
	for _, r := range res {
		if !r.Pass {
			bad++
			lines = append(lines, fmt.Sprintf("- %s %s (actual %s)", r.Metric, r.Expr, trim(r.Actual)))
		}
	}
	for _, f := range fnd {
		if f.Regressed {
			bad++
			lines = append(lines, "- regression "+f.String())
		}
	}
	head := fmt.Sprintf("classload %q: PASSED (%d checks)", s.Name, len(res)+len(fnd))
	if bad > 0 {
		head = fmt.Sprintf("classload %q: FAILED (%d of %d checks)", s.Name, bad, len(res)+len(fnd))
	}
	return strings.Join(append([]string{head}, lines...), "\n")
}

// Notify POSTs {"text": ...} (Slack, Mattermost and Discord-compatible via
// "content" too) to a webhook. Only http(s) URLs are accepted.
func Notify(hook string, text string) error {
	u, err := url.Parse(hook)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("webhook must be an http(s) URL")
	}
	body, _ := json.Marshal(map[string]string{"text": text, "content": text})
	c := &http.Client{Timeout: 10 * time.Second}
	resp, err := c.Post(hook, "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webhook answered %s", resp.Status)
	}
	return nil
}

// WritePrometheus writes the summary in Prometheus text exposition format
// (usable with the node_exporter textfile collector or a pushgateway).
func WritePrometheus(w io.Writer, s *Summary) error {
	names := s.names()
	sort.Strings(names)
	for _, n := range names {
		m := s.Metrics[n]
		base := "classload_" + sanitize(n)
		for _, kv := range []struct {
			k string
			v float64
		}{{"count", m.Count}, {"rate", m.Rate}, {"min", m.Min}, {"max", m.Max}, {"avg", m.Avg}, {"p50", m.Med}, {"p90", m.P90}, {"p95", m.P95}, {"p99", m.P99}} {
			if _, err := fmt.Fprintf(w, "%s_%s{test=%q} %s\n", base, kv.k, s.Name, trim(kv.v)); err != nil {
				return err
			}
		}
	}
	return nil
}

func sanitize(n string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' {
			return r
		}
		return '_'
	}, n)
}
