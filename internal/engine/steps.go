package engine

import (
	crand "crypto/rand"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/scenario"
	"github.com/lumiocraft/classload/internal/spec"
)

// resolveStep renders every {{template}} in the step with the scenario
// package's renderer (one implementation for the validator and the engine).
// An undefined variable is an error: the step fails and nothing is sent.
func resolveStep(st spec.Step, v *vu, files *fileStore) (spec.Step, error) {
	env := scenario.Env{VU: v.sess.VU, Rand: v.rng, Lookup: v.sess.Get}
	render := func(s string) (string, error) { return scenario.Render(s, env) }
	out := st
	var err error
	if st.HTTP != nil {
		h := *st.HTTP
		if h.Path, err = render(h.Path); err != nil {
			return st, err
		}
		if h.Body, err = render(h.Body); err != nil {
			return st, err
		}
		if len(h.Headers) > 0 {
			hd := make(map[string]string, len(h.Headers))
			for k, val := range h.Headers {
				if hd[k], err = render(val); err != nil {
					return st, err
				}
			}
			h.Headers = hd
		}
		if err = buildBody(&h, render, files); err != nil {
			return st, err
		}
		out.HTTP = &h
	}
	if st.WS != nil {
		w := *st.WS
		if w.Path, err = render(w.Path); err != nil {
			return st, err
		}
		if w.Message, err = render(w.Message); err != nil {
			return st, err
		}
		out.WS = &w
	}
	if st.GraphQL != nil {
		g := *st.GraphQL
		if g.Path, err = render(g.Path); err != nil {
			return st, err
		}
		if g.Query, err = render(g.Query); err != nil {
			return st, err
		}
		if g.OperationName, err = render(g.OperationName); err != nil {
			return st, err
		}
		if len(g.Variables) > 0 {
			vs := make(map[string]string, len(g.Variables))
			for k, val := range g.Variables {
				if vs[k], err = render(val); err != nil {
					return st, err
				}
			}
			g.Variables = vs
		}
		if len(g.Headers) > 0 {
			hd := make(map[string]string, len(g.Headers))
			for k, val := range g.Headers {
				if hd[k], err = render(val); err != nil {
					return st, err
				}
			}
			g.Headers = hd
		}
		out.GraphQL = &g
	}
	if st.GRPC != nil {
		g := *st.GRPC
		if g.RPC, err = render(g.RPC); err != nil {
			return st, err
		}
		if g.Message, err = render(g.Message); err != nil {
			return st, err
		}
		if len(g.Messages) > 0 {
			ms := make([]string, len(g.Messages))
			for i, m := range g.Messages {
				if ms[i], err = render(m); err != nil {
					return st, err
				}
			}
			g.Messages = ms
		}
		if len(g.Metadata) > 0 {
			md := make(map[string]string, len(g.Metadata))
			for k, val := range g.Metadata {
				if md[k], err = render(val); err != nil {
					return st, err
				}
			}
			g.Metadata = md
		}
		out.GRPC = &g
	}
	return out, nil
}

// applyExtracts stores each extracted value in the session. A value that is
// not found takes its default when one is set. It is reported as missing only
// when the extract is required: otherwise the variable is left unset, and a
// later {{var}} that names it fails loudly at render time.
func applyExtracts(st spec.Step, r proto.Response, sess *proto.Session) (missing []string) {
	for _, e := range st.Extract {
		val, err := scenario.Extract(e, r)
		if err != nil {
			switch {
			case e.Default != "":
				sess.Set(e.Var, e.Default)
			case e.Required:
				missing = append(missing, e.Var+": "+err.Error())
			}
			continue
		}
		sess.Set(e.Var, val)
	}
	return
}

// recordValue reads the value a Record asks for from a response.
// ok2 is the truth value for a rate metric.
func recordValue(rec spec.Record, r proto.Response) (v float64, ok2 bool, found bool) {
	switch rec.From {
	case "duration":
		return float64(r.End.Sub(r.Start)) / float64(time.Millisecond), true, true
	case "size":
		return float64(r.BytesIn), true, true
	case "status":
		return float64(r.Status), r.Status < 400, true
	case "count":
		return 1, true, true
	}
	raw, err := scenario.Extract(spec.Extract{Var: rec.Metric, From: rec.From, Expr: rec.Expr}, r)
	if err != nil {
		return 0, false, false
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true":
		return 1, true, true
	case "false":
		return 0, false, true
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false, false
	}
	return f, f != 0, true
}

// runChecks returns how many passed and failed.
func runChecks(st spec.Step, r proto.Response) (pass, fail int) {
	for _, c := range st.Checks {
		if ok, _ := scenario.Eval(c, r); ok {
			pass++
		} else {
			fail++
		}
	}
	return
}

func hasStatusCheck(st spec.Step) bool {
	for _, c := range st.Checks {
		if c.Kind == "status" || c.Kind == "status_in" {
			return true
		}
	}
	return false
}

func describeThreshold(t spec.Threshold) string {
	s := t.Metric
	if t.Scenario != "" {
		s += "{" + t.Scenario
		if t.Step != "" {
			s += "/" + t.Step
		}
		s += "}"
	}
	return fmt.Sprintf("%s %s %s %g", s, t.Agg, t.Op, t.Value)
}

// newUUID returns a random version 4 UUID.
func newUUID() string {
	var b [16]byte
	_, _ = crand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
