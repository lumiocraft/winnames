package metrics

import (
	"sort"
	"time"

	"github.com/HdrHistogram/hdrhistogram-go"
)

// This file lets several processes measure one test and merge the result:
// Store.Export captures everything a store knows in a form that is small to
// send (histograms are sparse) and adds up exactly. Merge of exports from N
// workers gives the same histograms as one store would have, which is the
// point: percentiles are never averaged.

// HistData is a sparse HDR histogram.
type HistData struct {
	Lo     int64         `json:"lo"`
	Hi     int64         `json:"hi"`
	Sig    int           `json:"sig"`
	Counts map[int]int64 `json:"counts,omitempty"` // index in the HDR count array -> count
}

func histData(h *hdrhistogram.Histogram) HistData {
	s := h.Export()
	d := HistData{Lo: s.LowestTrackableValue, Hi: s.HighestTrackableValue, Sig: int(s.SignificantFigures), Counts: map[int]int64{}}
	for i, c := range s.Counts {
		if c != 0 {
			d.Counts[i] = c
		}
	}
	return d
}

func newHistData() HistData {
	return HistData{Lo: 1000, Hi: hMax, Sig: hSigs, Counts: map[int]int64{}}
}

// Add adds o into d. The layouts must match, which they do for every store.
func (d *HistData) Add(o HistData) {
	if d.Counts == nil {
		d.Lo, d.Hi, d.Sig, d.Counts = o.Lo, o.Hi, o.Sig, map[int]int64{}
	}
	for i, c := range o.Counts {
		d.Counts[i] += c
	}
}

// Sub returns d minus o, bucket by bucket, never below zero. With cumulative
// histograms it yields what was recorded between two moments.
func (d HistData) Sub(o HistData) HistData {
	r := HistData{Lo: d.Lo, Hi: d.Hi, Sig: d.Sig, Counts: map[int]int64{}}
	for i, c := range d.Counts {
		if v := c - o.Counts[i]; v > 0 {
			r.Counts[i] = v
		}
	}
	return r
}

func (d HistData) Total() int64 {
	var n int64
	for _, c := range d.Counts {
		n += c
	}
	return n
}

func (d HistData) hdr() *hdrhistogram.Histogram {
	if d.Counts == nil {
		d = newHistData()
	}
	h := hdrhistogram.New(d.Lo, d.Hi, d.Sig)
	s := h.Export()
	for i, c := range d.Counts {
		if i >= 0 && i < len(s.Counts) {
			s.Counts[i] = c
		}
	}
	return hdrhistogram.Import(s)
}

// Dist summarises the histogram the same way Store.Snapshot does.
func (d HistData) Dist() Dist { return dist(d.hdr()) }

// BucketExport is one Stats worth of raw data.
type BucketExport struct {
	Count    int64             `json:"count"`
	Failed   int64             `json:"failed"`
	Dropped  int64             `json:"dropped"`
	BytesIn  int64             `json:"bytes_in"`
	BytesOut int64             `json:"bytes_out"`
	Errors   map[ErrKind]int64 `json:"errors,omitempty"`
	Status   map[int]int64     `json:"status,omitempty"`
	Service  HistData          `json:"service"`
	Response HistData          `json:"response"`
}

func exportBucket(b *bucket) BucketExport {
	e := BucketExport{Count: b.count, Failed: b.failed, Dropped: b.dropped, BytesIn: b.bin, BytesOut: b.bout,
		Errors: map[ErrKind]int64{}, Status: map[int]int64{}, Service: histData(b.svc), Response: histData(b.resp)}
	for k, v := range b.errs {
		e.Errors[k] = v
	}
	for k, v := range b.status {
		e.Status[k] = v
	}
	return e
}

func (a *BucketExport) add(o BucketExport) {
	a.Count += o.Count
	a.Failed += o.Failed
	a.Dropped += o.Dropped
	a.BytesIn += o.BytesIn
	a.BytesOut += o.BytesOut
	if a.Errors == nil {
		a.Errors = map[ErrKind]int64{}
	}
	if a.Status == nil {
		a.Status = map[int]int64{}
	}
	for k, v := range o.Errors {
		a.Errors[k] += v
	}
	for k, v := range o.Status {
		a.Status[k] += v
	}
	a.Service.Add(o.Service)
	a.Response.Add(o.Response)
}

// Stats turns the raw data into the usual summary.
func (a BucketExport) Stats() Stats {
	e := make(map[ErrKind]int64, len(a.Errors))
	for k, v := range a.Errors {
		e[k] = v
	}
	st := make(map[int]int64, len(a.Status))
	for k, v := range a.Status {
		st[k] = v
	}
	return Stats{Count: a.Count, Failed: a.Failed, Dropped: a.Dropped, BytesIn: a.BytesIn, BytesOut: a.BytesOut,
		Service: a.Service.Dist(), Response: a.Response.Dist(), Errors: e, Status: st}
}

// StepExport carries one (scenario, step) series.
type StepExport struct {
	Scenario string       `json:"scenario"`
	Step     string       `json:"step"`
	Data     BucketExport `json:"data"`
}

// PointExport is one second of the time series: the counters, the sum
// needed to merge means, and the latency histograms so merged percentiles
// stay exact (percentiles are never averaged).
type PointExport struct {
	Second int64 `json:"s"` // seconds since the store started
	// Span is the number of seconds a folded cell covers (0 for a live
	// second). Its counters are raw totals, so they merge additively; a
	// snapshot divides them by Span to read as per-second values.
	Span    int64    `json:"span,omitempty"`
	Count   int64    `json:"count"`
	Failed  int64    `json:"failed"`
	Dropped int64    `json:"dropped"`
	SumNs   int64    `json:"sum_ns"`
	MaxNs   int64    `json:"max_ns"`
	BytesIn int64    `json:"bytes_in"`
	VUs     int      `json:"vus"` // peak active VUs that second
	Svc     HistData `json:"svc"`
	Resp    HistData `json:"resp"`
}

// Export is everything a store knows, cumulative.
type Export struct {
	Started time.Time `json:"started"`
	// LastEnd is the end of the most recent sample: how far the recorded
	// data actually reaches. Merged exports take the latest.
	LastEnd      time.Time               `json:"last_end,omitempty"`
	Total        BucketExport            `json:"total"`
	ByScenario   map[string]BucketExport `json:"by_scenario,omitempty"`
	Steps        []StepExport            `json:"steps,omitempty"`
	Points       []PointExport           `json:"points,omitempty"`
	Iterations   int64                   `json:"iterations"`
	IterationsOK int64                   `json:"iterations_ok"`
	ChecksPassed int64                   `json:"checks_passed"`
	ChecksFailed int64                   `json:"checks_failed"`
	VUs          int                     `json:"vus"`
}

// Export captures the store right now.
func (m *Store) Export() Export {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := Export{Started: m.started, LastEnd: m.lastEnd, Total: exportBucket(m.total), ByScenario: map[string]BucketExport{},
		Iterations: m.iters, IterationsOK: m.itersOK, ChecksPassed: m.chkOK, ChecksFailed: m.chkFail}
	for k, b := range m.scen {
		e.ByScenario[k] = exportBucket(b)
	}
	for k, b := range m.step {
		e.Steps = append(e.Steps, StepExport{Scenario: k.Scenario, Step: k.Step, Data: exportBucket(b)})
	}
	sort.Slice(e.Steps, func(i, j int) bool {
		if e.Steps[i].Scenario != e.Steps[j].Scenario {
			return e.Steps[i].Scenario < e.Steps[j].Scenario
		}
		return e.Steps[i].Step < e.Steps[j].Step
	})
	for _, v := range m.vus {
		e.VUs += v
	}
	// Folded spans export as one point per span, keyed at the span start.
	// Workers on the common clock fold at the same run-relative boundaries,
	// so their coarse cells line up; a worker a poll behind briefly shows
	// fine seconds another worker already folded, which merge additively.
	for key, c := range m.pcoarse {
		e.Points = append(e.Points, PointExport{Second: key * coarseSpan, Span: coarseSpan,
			Count: c.count, Failed: c.failed, Dropped: c.dropped, SumNs: c.sumNs,
			MaxNs: c.maxNs, BytesIn: c.bytesIn, VUs: c.vus, Svc: c.svc, Resp: c.resp})
	}
	for sec, p := range m.points {
		pe := PointExport{Second: sec, Count: p.Count, Failed: p.Failed, Dropped: p.Dropped, SumNs: m.sumNs[sec], MaxNs: p.MaxNs, BytesIn: p.BytesIn, VUs: p.VUs,
			Svc: newHistData(), Resp: newHistData()}
		if h := m.psec[sec]; h != nil {
			pe.Svc = histData(h.svc)
			pe.Resp = histData(h.resp)
		} else if d, ok := m.pdone[sec]; ok {
			pe.Svc, pe.Resp = d.svc, d.resp
		}
		e.Points = append(e.Points, pe)
	}
	sort.Slice(e.Points, func(i, j int) bool { return e.Points[i].Second < e.Points[j].Second })
	return e
}

// Merge adds exports from several processes that ran the same test at the
// same time. Second N of every export is treated as the same second; the
// workers are started on a common clock, so they line up.
func Merge(parts ...Export) Export {
	out := Export{ByScenario: map[string]BucketExport{}}
	steps := map[Series]*StepExport{}
	pts := map[int64]*PointExport{}
	for _, p := range parts {
		if out.Started.IsZero() || (!p.Started.IsZero() && p.Started.Before(out.Started)) {
			out.Started = p.Started
		}
		if p.LastEnd.After(out.LastEnd) {
			out.LastEnd = p.LastEnd
		}
		out.Total.add(p.Total)
		for k, b := range p.ByScenario {
			x := out.ByScenario[k]
			x.add(b)
			out.ByScenario[k] = x
		}
		for _, s := range p.Steps {
			k := Series{s.Scenario, s.Step}
			x := steps[k]
			if x == nil {
				x = &StepExport{Scenario: s.Scenario, Step: s.Step}
				steps[k] = x
			}
			x.Data.add(s.Data)
		}
		for _, pt := range p.Points {
			x := pts[pt.Second]
			if x == nil {
				x = &PointExport{Second: pt.Second}
				pts[pt.Second] = x
			}
			// An export is untrusted input from a worker: a Span beyond the
			// real fold width would shrink every per-second value, and a
			// negative one is meaningless. Clamp it to 0..coarseSpan.
			sp := pt.Span
			if sp < 0 {
				sp = 0
			}
			if sp > coarseSpan {
				sp = coarseSpan
			}
			if sp > x.Span {
				x.Span = sp
			}
			x.Count += pt.Count
			x.Failed += pt.Failed
			x.Dropped += pt.Dropped
			x.SumNs += pt.SumNs
			x.BytesIn += pt.BytesIn
			x.VUs += pt.VUs // workers run in parallel: per-second VUs add up
			x.Svc.Add(pt.Svc)
			x.Resp.Add(pt.Resp)
			if pt.MaxNs > x.MaxNs {
				x.MaxNs = pt.MaxNs
			}
		}
		out.Iterations += p.Iterations
		out.IterationsOK += p.IterationsOK
		out.ChecksPassed += p.ChecksPassed
		out.ChecksFailed += p.ChecksFailed
		out.VUs += p.VUs
	}
	for _, s := range steps {
		out.Steps = append(out.Steps, *s)
	}
	sort.Slice(out.Steps, func(i, j int) bool {
		if out.Steps[i].Scenario != out.Steps[j].Scenario {
			return out.Steps[i].Scenario < out.Steps[j].Scenario
		}
		return out.Steps[i].Step < out.Steps[j].Step
	})
	for _, p := range pts {
		out.Points = append(out.Points, *p)
	}
	sort.Slice(out.Points, func(i, j int) bool { return out.Points[i].Second < out.Points[j].Second })
	return out
}

// Snapshot builds the same view Store.Snapshot gives, from exported data.
func (e Export) Snapshot() Snapshot {
	s := Snapshot{Started: e.Started, Taken: time.Now(), LastEnd: e.LastEnd, Total: e.Total.Stats(),
		ByScenario: map[string]Stats{}, ByStep: map[Series]Stats{},
		Iterations: e.Iterations, IterationsOK: e.IterationsOK, ChecksPassed: e.ChecksPassed, ChecksFailed: e.ChecksFailed}
	for k, b := range e.ByScenario {
		s.ByScenario[k] = b.Stats()
	}
	for _, st := range e.Steps {
		s.ByStep[Series{st.Scenario, st.Step}] = st.Data.Stats()
	}
	for _, p := range e.Points {
		// A folded cell holds raw totals for its span; consumers read points
		// as per-second values, so divide (rounded), as Store.coarsePoint does.
		perSec := func(n int64) int64 { return n }
		if p.Span > 1 {
			perSec = func(n int64) int64 { return (n + p.Span/2) / p.Span }
		}
		pt := Point{T: e.Started.Add(time.Duration(p.Second) * time.Second), Count: perSec(p.Count), Failed: perSec(p.Failed), Dropped: perSec(p.Dropped), MaxNs: p.MaxNs, BytesIn: perSec(p.BytesIn), VUs: p.VUs}
		if ok := p.Count - p.Dropped; ok > 0 {
			pt.MeanNs = p.SumNs / ok
		}
		if rp := p.Resp.hdr(); rp.TotalCount() > 0 {
			pt.P50Ns = rp.ValueAtQuantile(50)
			pt.P95Ns = rp.ValueAtQuantile(95)
			pt.P99Ns = rp.ValueAtQuantile(99)
		}
		if sv := p.Svc.hdr(); sv.TotalCount() > 0 {
			pt.SvcP95Ns = sv.ValueAtQuantile(95)
		}
		s.Points = append(s.Points, pt)
	}
	s.Hist = e.Total.Response.Buckets()
	s.markPartial()
	return s
}

// Buckets bins the histogram on the shared 1ms*1.42^i grid.
func (d HistData) Buckets() []int64 {
	return buckets(d.hdr())
}
