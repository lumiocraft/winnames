// Package metrics records what happened during a run: one Sample per request,
// aggregated into HDR histograms (service time and corrected response time),
// counters and a per-second time series. It is safe for concurrent use.
package metrics

import (
	"sort"
	"sync"
	"time"

	"github.com/HdrHistogram/hdrhistogram-go"
)

// ErrKind classifies a failed request.
type ErrKind string

const (
	ErrNone    ErrKind = ""
	ErrTimeout ErrKind = "timeout"
	ErrNetwork ErrKind = "network"
	ErrDial    ErrKind = "dial"    // connect failed: refused, no route, DNS
	ErrReset   ErrKind = "reset"   // connection reset mid-request
	ErrFD      ErrKind = "fd"      // local exhaustion: too many open files
	ErrStatus  ErrKind = "status"  // transport worked, status code was a failure (>=400 or 3xx unexpected)
	ErrCheck   ErrKind = "check"   // a Check on the response failed
	ErrDropped ErrKind = "dropped" // open model: arrival could not start because no VU was free
)

// NoSample reports whether a failure carries no latency sample: the
// request never got a response worth timing.
func (k ErrKind) NoSample() bool {
	switch k {
	case ErrTimeout, ErrNetwork, ErrDial, ErrReset, ErrFD:
		return true
	}
	return false
}

// Sample is one finished request, step or dropped arrival.
type Sample struct {
	Scenario string
	Step     string
	Protocol string
	// Intended is when the request should have started under the workload
	// model. Start is when it actually did. For the closed model they are
	// equal. For the open model Start-Intended is queueing delay, which is
	// included in Response and is what removes coordinated omission.
	Intended time.Time
	Start    time.Time
	End      time.Time
	Status   int
	BytesIn  int64
	BytesOut int64
	Err      ErrKind
}

// Service is the time the system took to answer (End-Start).
func (s Sample) Service() time.Duration { return s.End.Sub(s.Start) }

// Response is what a user arriving on schedule would have waited (End-Intended).
func (s Sample) Response() time.Duration { return s.End.Sub(s.Intended) }

// Recorder is what the engine writes to and what dashboards and reporters read from.
type Recorder interface {
	Record(Sample)
	Iteration(scenario string, ok bool)
	VUs(scenario string, active int)
	Snapshot() Snapshot
}

// Series keys a metric by scenario and step. Empty strings mean "all".
type Series struct{ Scenario, Step string }

// Stats is the summary of one series. Durations are in nanoseconds.
type Stats struct {
	Count, Failed, Dropped int64
	BytesIn, BytesOut      int64
	Service                Dist
	Response               Dist // corrected: measured from the intended start
	Errors                 map[ErrKind]int64
	Status                 map[int]int64
}

// Dist is a latency distribution summary in nanoseconds.
type Dist struct {
	Min, Max, Mean           int64
	P50, P90, P95, P99, P999 int64
}

// Point is one second of the time series. P50Ns/P95Ns/P99Ns/P999Ns are the
// corrected response latency of that second; SvcP95Ns is the uncorrected
// service view. Zero when the second carried no latency samples.
type Point struct {
	T        time.Time
	Count    int64
	Failed   int64
	Dropped  int64
	MeanNs   int64
	MaxNs    int64
	P50Ns    int64
	P95Ns    int64
	P99Ns    int64
	P999Ns   int64
	SvcP95Ns int64
	BytesIn  int64
	VUs      int
	// Partial marks a trailing second with under half a second of traffic
	// (the run ended into it, or it is the live second): a series that
	// reads every point as one full second must drop or flag it, or the
	// final rps value dips to a fraction of the real rate.
	Partial bool
}

// partialCoverage is the coverage under which a second counts as partial.
const partialCoverage = 500 * time.Millisecond

// Snapshot is a consistent copy of everything recorded so far.
type Snapshot struct {
	Started, Taken time.Time
	// LastEnd is the end time of the most recent sample: the wall clock the
	// recorded data actually reaches, before the run's graceful-stop tail.
	// Zero when nothing has been recorded yet.
	LastEnd      time.Time
	Total        Stats
	ByScenario   map[string]Stats
	ByStep       map[Series]Stats
	Points       []Point
	Iterations   int64
	IterationsOK int64
	ChecksPassed int64
	ChecksFailed int64
	// Hist is the corrected response latency of the whole run, binned on
	// the shared 1ms*1.42^i grid (see Buckets).
	Hist []int64
}

const (
	hMax  = int64(time.Hour)
	hSigs = 3
)

type bucket struct {
	count, failed, dropped, bin, bout int64
	errs                              map[ErrKind]int64
	status                            map[int]int64
	svc, resp                         *hdrhistogram.Histogram
}

func newBucket() *bucket {
	return &bucket{
		errs:   map[ErrKind]int64{},
		status: map[int]int64{},
		svc:    hdrhistogram.New(1000, hMax, hSigs),
		resp:   hdrhistogram.New(1000, hMax, hSigs),
	}
}

func (b *bucket) add(s Sample) {
	b.count++
	b.bin += s.BytesIn
	b.bout += s.BytesOut
	if s.Status != 0 {
		b.status[s.Status]++
	}
	if s.Err == ErrDropped {
		b.dropped++
		b.failed++
		b.errs[s.Err]++
		return
	}
	if s.Err != ErrNone {
		b.failed++
		b.errs[s.Err]++
	}
	if s.Err.NoSample() {
		return // failures with no response carry no latency sample
	}
	clamp := func(d time.Duration) int64 {
		v := int64(d)
		if v < 1000 {
			v = 1000
		}
		if v > hMax {
			v = hMax
		}
		return v
	}
	_ = b.svc.RecordValue(clamp(s.Service()))
	_ = b.resp.RecordValue(clamp(s.Response()))
}

func dist(h *hdrhistogram.Histogram) Dist {
	if h.TotalCount() == 0 {
		return Dist{}
	}
	return Dist{
		Min: h.Min(), Max: h.Max(), Mean: int64(h.Mean()),
		P50: h.ValueAtQuantile(50), P90: h.ValueAtQuantile(90), P95: h.ValueAtQuantile(95),
		P99: h.ValueAtQuantile(99), P999: h.ValueAtQuantile(99.9),
	}
}

func (b *bucket) stats() Stats {
	e := make(map[ErrKind]int64, len(b.errs))
	for k, v := range b.errs {
		e[k] = v
	}
	st := make(map[int]int64, len(b.status))
	for k, v := range b.status {
		st[k] = v
	}
	return Stats{Count: b.count, Failed: b.failed, Dropped: b.dropped, BytesIn: b.bin, BytesOut: b.bout,
		Service: dist(b.svc), Response: dist(b.resp), Errors: e, Status: st}
}

// secHist holds the latency samples of one second of the time series.
type secHist struct {
	svc, resp *hdrhistogram.Histogram
}

func newSecHist() *secHist {
	return &secHist{svc: hdrhistogram.New(1000, hMax, hSigs), resp: hdrhistogram.New(1000, hMax, hSigs)}
}

// secData is a finished second kept in sparse form.
type secData struct{ svc, resp HistData }

// Retention for long soaks. Seconds stay exact (1s granularity, sparse
// histograms) for retainSeconds; older data folds into coarseSpan-second
// cells whose merged histograms keep percentiles exact at the coarser
// granularity. Memory is then bounded by the window, not the run length:
// about 300 sparse seconds plus one cell per minute. Runs shorter than
// retainSeconds are completely unaffected.
const (
	retainSeconds = 300
	coarseSpan    = 60
)

// coarseCell is one folded span of older seconds.
type coarseCell struct {
	svc, resp              HistData
	count, failed, dropped int64
	sumNs, maxNs, bytesIn  int64
	vus                    int // peak over the span
}

// compactSeconds turns every per-second histogram older than 3 seconds before
// cur into sparse data and writes its percentiles into the point. Without this
// two full HDR histograms stayed in memory for every second of the run (about
// 140 KB per second, so a one-hour soak held about 500 MB). Seconds older than
// retainSeconds fold straight into their coarse cell instead, bounding the
// sparse data too (see coarseCell).
func (m *Store) compactSeconds(cur int64) {
	for sec, h := range m.psec {
		if sec >= cur-3 {
			continue
		}
		if old, ok := m.pdone[sec]; ok { // a late sample re-opened a compacted second: merge it back
			rs, ss := old.resp.hdr(), old.svc.hdr()
			rs.Merge(h.resp)
			ss.Merge(h.svc)
			h = &secHist{svc: ss, resp: rs}
		}
		if sec < cur-retainSeconds {
			m.foldSecond(sec, secData{svc: histData(h.svc), resp: histData(h.resp)})
			delete(m.pdone, sec) // a re-opened coarse second replaces its earlier fold
			delete(m.psec, sec)
			continue
		}
		if p := m.points[sec]; p != nil {
			if h.resp.TotalCount() > 0 {
				p.P50Ns = h.resp.ValueAtQuantile(50)
				p.P95Ns = h.resp.ValueAtQuantile(95)
				p.P99Ns = h.resp.ValueAtQuantile(99)
				p.P999Ns = h.resp.ValueAtQuantile(99.9)
			}
			if h.svc.TotalCount() > 0 {
				p.SvcP95Ns = h.svc.ValueAtQuantile(95)
			}
		}
		m.pdone[sec] = secData{svc: histData(h.svc), resp: histData(h.resp)}
		delete(m.psec, sec)
	}
	// Fold aged-out compacted seconds and aged-out drop-only seconds (which
	// never had a histogram). Both maps stay window-sized after this, so the
	// scans are cheap.
	for sec, d := range m.pdone {
		if sec < cur-retainSeconds {
			m.foldSecond(sec, d)
			delete(m.pdone, sec)
		}
	}
	for sec := range m.points {
		if sec < cur-retainSeconds {
			m.foldSecond(sec, secData{})
		}
	}
}

// foldSecond merges one old second into its coarse cell and drops the
// per-second records. Caller holds mu; the second must already be out of the
// live window. An empty sd folds counters only (drop-only seconds).
func (m *Store) foldSecond(sec int64, sd secData) {
	key := sec / coarseSpan
	c := m.pcoarse[key]
	if c == nil {
		c = &coarseCell{svc: newHistData(), resp: newHistData()}
		m.pcoarse[key] = c
	}
	if sd.svc.Total() > 0 {
		c.svc.Add(sd.svc)
	}
	if sd.resp.Total() > 0 {
		c.resp.Add(sd.resp)
	}
	if p := m.points[sec]; p != nil {
		c.count += p.Count
		c.failed += p.Failed
		c.dropped += p.Dropped
		c.bytesIn += p.BytesIn
		if p.MaxNs > c.maxNs {
			c.maxNs = p.MaxNs
		}
		if p.VUs > c.vus {
			c.vus = p.VUs
		}
		delete(m.points, sec)
	}
	c.sumNs += m.sumNs[sec]
	delete(m.sumNs, sec)
}

// coarsePoint renders one folded cell as a Point dated at the span start.
// Live points cover one second, and consumers read every point's counters as
// per-second values (rps, errors/s), so a folded cell's counters are divided
// by the span: a raw 60s total would show 60x too much (a Peak RPS KPI of
// 1200 for a 20 rps run). Latency quantiles, max, mean and VU peak are
// per-request or level values and stay untouched.
func (m *Store) coarsePoint(key int64, c *coarseCell) Point {
	perSec := func(n int64) int64 { return (n + coarseSpan/2) / coarseSpan }
	p := Point{T: m.started.Add(time.Duration(key*coarseSpan) * time.Second),
		Count: perSec(c.count), Failed: perSec(c.failed), Dropped: perSec(c.dropped), MaxNs: c.maxNs, BytesIn: perSec(c.bytesIn), VUs: c.vus}
	if ok := c.count - c.dropped; ok > 0 {
		p.MeanNs = c.sumNs / ok
	}
	if h := c.resp.hdr(); h.TotalCount() > 0 {
		p.P50Ns = h.ValueAtQuantile(50)
		p.P95Ns = h.ValueAtQuantile(95)
		p.P99Ns = h.ValueAtQuantile(99)
		p.P999Ns = h.ValueAtQuantile(99.9)
	}
	if h := c.svc.hdr(); h.TotalCount() > 0 {
		p.SvcP95Ns = h.ValueAtQuantile(95)
	}
	return p
}

// coarseKeys returns the folded span keys, oldest first.
func (m *Store) coarseKeys() []int64 {
	keys := make([]int64, 0, len(m.pcoarse))
	for k := range m.pcoarse {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	return keys
}

// Store is the default Recorder.
type Store struct {
	mu      sync.Mutex
	started time.Time
	lastEnd time.Time // latest sample end; zero until the first sample
	total   *bucket
	scen    map[string]*bucket
	step    map[Series]*bucket
	points  map[int64]*Point
	sumNs   map[int64]int64
	psec    map[int64]*secHist
	pdone   map[int64]secData     // seconds older than the live window, compacted to sparse data
	pcoarse map[int64]*coarseCell // seconds older than retainSeconds, folded per coarseSpan
	vus     map[string]int
	iters   int64
	itersOK int64
	chkOK   int64
	chkFail int64
}

// NewStore starts the clock for the time series.
func NewStore() *Store {
	return &Store{started: time.Now(), total: newBucket(), scen: map[string]*bucket{}, step: map[Series]*bucket{},
		points: map[int64]*Point{}, sumNs: map[int64]int64{}, psec: map[int64]*secHist{}, pdone: map[int64]secData{},
		pcoarse: map[int64]*coarseCell{}, vus: map[string]int{}}
}

func (m *Store) Record(s Sample) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.End.After(m.lastEnd) {
		m.lastEnd = s.End
	}
	m.total.add(s)
	sb := m.scen[s.Scenario]
	if sb == nil {
		sb = newBucket()
		m.scen[s.Scenario] = sb
	}
	sb.add(s)
	k := Series{s.Scenario, s.Step}
	tb := m.step[k]
	if tb == nil {
		tb = newBucket()
		m.step[k] = tb
	}
	tb.add(s)
	sec := int64(s.End.Sub(m.started) / time.Second)
	if sec < 0 {
		sec = 0
	}
	p := m.points[sec]
	if p == nil {
		p = &Point{T: m.started.Add(time.Duration(sec) * time.Second)}
		m.points[sec] = p
	}
	p.Count++
	p.BytesIn += s.BytesIn
	if s.Err != ErrNone {
		p.Failed++
	}
	if s.Err == ErrDropped {
		p.Dropped++
	}
	if s.Err != ErrDropped {
		d := int64(s.Service())
		m.sumNs[sec] += d
		if d > p.MaxNs {
			p.MaxNs = d
		}
		if !s.Err.NoSample() {
			h := m.psec[sec]
			if h == nil {
				h = newSecHist()
				m.psec[sec] = h
				m.compactSeconds(sec)
			}
			_ = h.svc.RecordValue(clampNs(d))
			_ = h.resp.RecordValue(clampNs(int64(s.Response())))
		}
	}
}

// clampNs keeps a duration inside the histogram range.
func clampNs(v int64) int64 {
	if v < 1000 {
		v = 1000
	}
	if v > hMax {
		v = hMax
	}
	return v
}

// Iteration counts one finished scenario iteration.
func (m *Store) Iteration(scenario string, ok bool) {
	m.mu.Lock()
	m.iters++
	if ok {
		m.itersOK++
	}
	m.mu.Unlock()
}

// Check counts a pass or fail of a Check.
func (m *Store) Check(pass bool) {
	m.mu.Lock()
	if pass {
		m.chkOK++
	} else {
		m.chkFail++
	}
	m.mu.Unlock()
}

// VUs reports the current number of active virtual users of a scenario.
// The running total is stamped into the current second's point (its peak
// value), so the time series keeps the ramp after the run ends.
func (m *Store) VUs(scenario string, active int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.vus[scenario] = active
	total := 0
	for _, v := range m.vus {
		total += v
	}
	sec := int64(time.Since(m.started) / time.Second)
	p := m.points[sec]
	if p == nil {
		p = &Point{T: m.started.Add(time.Duration(sec) * time.Second)}
		m.points[sec] = p
	}
	if total > p.VUs {
		p.VUs = total
	}
}

func (m *Store) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	snap := Snapshot{Started: m.started, Taken: time.Now(), LastEnd: m.lastEnd, Total: m.total.stats(),
		ByScenario: map[string]Stats{}, ByStep: map[Series]Stats{},
		Iterations: m.iters, IterationsOK: m.itersOK, ChecksPassed: m.chkOK, ChecksFailed: m.chkFail}
	for k, b := range m.scen {
		snap.ByScenario[k] = b.stats()
	}
	for k, b := range m.step {
		snap.ByStep[k] = b.stats()
	}
	for _, k := range m.coarseKeys() {
		snap.Points = append(snap.Points, m.coarsePoint(k, m.pcoarse[k]))
	}
	keys := make([]int64, 0, len(m.points))
	for k := range m.points {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	for _, k := range keys {
		p := *m.points[k]
		ok := p.Count - p.Dropped
		if ok > 0 {
			p.MeanNs = m.sumNs[k] / ok
		}
		if h := m.psec[k]; h != nil {
			if h.resp.TotalCount() > 0 {
				p.P50Ns = h.resp.ValueAtQuantile(50)
				p.P95Ns = h.resp.ValueAtQuantile(95)
				p.P99Ns = h.resp.ValueAtQuantile(99)
				p.P999Ns = h.resp.ValueAtQuantile(99.9)
			}
			if h.svc.TotalCount() > 0 {
				p.SvcP95Ns = h.svc.ValueAtQuantile(95)
			}
		}
		snap.Points = append(snap.Points, p)
	}
	snap.Hist = buckets(m.total.resp)
	snap.markPartial()
	return snap
}

// FullPoints is the time series without trailing partial seconds: the view
// every per-second consumer (rps series, peak rps) should read.
func (s Snapshot) FullPoints() []Point {
	pts := s.Points
	for len(pts) > 0 && pts[len(pts)-1].Partial {
		pts = pts[:len(pts)-1]
	}
	return pts
}

// markPartial flags trailing points whose second has under partialCoverage of
// traffic. Coarse cells are per-second averages already and never partial.
func (s *Snapshot) markPartial() {
	if s.LastEnd.IsZero() {
		return
	}
	for i := len(s.Points) - 1; i >= 0; i-- {
		p := &s.Points[i]
		cover := s.LastEnd.Sub(p.T)
		if cover >= time.Second {
			return // a full second: everything older is full too
		}
		if cover >= 0 && cover < partialCoverage {
			p.Partial = true
			continue
		}
		return
	}
}

// NBuckets is the shared latency-bucket count of the 1ms*1.42^i grid the
// dashboard, the report and the CLI all draw.
const NBuckets = 22

// BucketLowerMs is the lower bound of bucket i in milliseconds (1.42^i).
func BucketLowerMs(i int) float64 {
	v := 1.0
	for ; i > 0; i-- {
		v *= 1.42
	}
	return v
}

// bucketIndex bins a latency in nanoseconds into the grid, clamped to the
// last bucket, matching the dashboard's own binning.
func bucketIndex(ns int64) int {
	msV := float64(ns) / 1e6
	i := 0
	for lo := 1.42; lo <= msV && i < NBuckets-1; lo *= 1.42 {
		i++
	}
	return i
}

// buckets counts a histogram into the grid.
func buckets(h *hdrhistogram.Histogram) []int64 {
	out := make([]int64, NBuckets)
	for _, bar := range h.Distribution() {
		if bar.Count <= 0 {
			continue
		}
		out[bucketIndex(bar.To)] += bar.Count
	}
	return out
}

// Buckets returns the corrected response latency of the run so far, binned
// on the shared grid: entry i counts samples in [1.42^i, 1.42^(i+1)) ms,
// with everything at or above 1.42^21 ms in the last entry.
func (m *Store) Buckets() []int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return buckets(m.total.resp)
}
