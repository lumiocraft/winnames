package check

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/lumiocraft/classload/internal/safety"
)

type checkFn func(ctx context.Context, r *run, d Def) (*Finding, string)

// find builds a finding from the catalogue entry. Evidence is redacted and cut to 512 bytes.
func find(d Def, conf Confidence, url, evidence string) *Finding {
	evidence = safety.RedactText(evidence)
	if len(evidence) > 512 {
		evidence = evidence[:512] + "..."
	}
	return &Finding{ID: d.ID, Title: d.Title, Category: d.Category, Severity: d.Severity, Confidence: conf,
		URL: safety.RedactURL(url), Evidence: evidence, Fix: d.Fix, Ref: d.Ref, CWE: d.CWE}
}

// try sends a probe and remembers a budget error so Run can report the check as skipped.
func (r *run) try(ctx context.Context, q req) *resp {
	x, err := r.send(ctx, q)
	if err != nil {
		if errors.Is(err, ErrBudget) {
			r.lastErr = err
		}
		return nil
	}
	return x
}

func isHTML(x *resp) bool {
	return x != nil && strings.Contains(strings.ToLower(x.Header.Get("Content-Type")), "text/html")
}

// htmlPages returns the pages that answered with HTML.
func htmlPages(pgs []*page) []*page {
	var o []*page
	for _, p := range pgs {
		if p.R.Err == nil && isHTML(p.R) {
			o = append(o, p)
		}
	}
	return o
}

func hdrLine(h http.Header, name string) string {
	v := h.Values(name)
	if len(v) == 0 {
		return name + ": (absent)"
	}
	return name + ": " + strings.Join(v, ", ")
}

func ok2xx(x *resp) bool { return x != nil && x.Status >= 200 && x.Status < 300 }

func short(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

var _ = fmt.Sprintf
