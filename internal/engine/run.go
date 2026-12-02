package engine

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"net/http/cookiejar"
	"sync"
	"sync/atomic"
	"time"

	"github.com/HdrHistogram/hdrhistogram-go"

	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/scenario"
	"github.com/lumiocraft/classload/internal/spec"
)

type runner struct {
	cfg    Config
	store  *metrics.Store
	ctx    context.Context // hard stop: user cancel or threshold abort
	cancel context.CancelFunc
	seed   int64
	lim    *limiter
	causes sync.Map // metrics.ErrKind -> first error message seen, for the end-of-run cause line

	ivMu  sync.Mutex
	iv    *hdrhistogram.Histogram // response latency of the current tick interval
	ivSvc *hdrhistogram.Histogram // service (uncorrected) latency of the current tick interval
	gen   genState                // generator self-monitoring
	abort atomic.Value            // string: why a threshold aborted the run
	knee  atomic.Value            // KneeInfo: the load when the abort threshold tripped
	vuSeq atomic.Int64
	vus   map[string]*atomic.Int64
	done  atomic.Bool

	files   *fileStore
	ex      *extras
	warmEnd time.Time         // samples that start before this are discarded
	shared  map[string]string // variables produced by setup, copied into every VU
	mix     []mixEntry        // weighted scenarios sharing one workload
	leader  string            // name of the scenario that carries the mix
	leadSc  spec.Scenario     // the leader: its pacing and graceful_stop govern the mix
	notes   []string
}

type mixEntry struct {
	sc  spec.Scenario
	cum float64
}

func run(ctx context.Context, cfg Config) (*Result, error) {
	if err := cfg.Decision.Err(); err != nil {
		return nil, err
	}
	if cfg.Test == nil || len(cfg.Test.Scenarios) == 0 {
		return nil, fmt.Errorf("test has no scenarios")
	}
	if err := checkPlan(cfg); err != nil {
		return nil, err
	}
	if cfg.Store == nil {
		cfg.Store = metrics.NewStore()
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r := &runner{lim: newLimiter(cfg.Decision.Effective.MaxRPS), cfg: cfg, store: cfg.Store, ctx: rctx, cancel: cancel, seed: cfg.Seed,
		iv: hdrhistogram.New(1000, int64(time.Hour), 3), ivSvc: hdrhistogram.New(1000, int64(time.Hour), 3), vus: map[string]*atomic.Int64{}}
	if r.seed == 0 {
		r.seed = time.Now().UnixNano()
	}
	for _, sc := range cfg.Test.Scenarios {
		r.vus[sc.Name] = new(atomic.Int64)
	}
	var err error
	if r.files, err = newFileStore(cfg.Test); err != nil {
		return nil, err
	}
	r.ex = newExtras(cfg.Test)
	r.shared = map[string]string{}
	if li := spec.WeightedLeader(cfg.Test); li >= 0 {
		r.leader = cfg.Test.Scenarios[li].Name
		r.leadSc = cfg.Test.Scenarios[li]
		var cum float64
		for _, sc := range cfg.Test.Scenarios {
			if sc.Weight > 0 {
				cum += sc.Weight
				r.mix = append(r.mix, mixEntry{sc, cum})
			}
		}
	}
	if len(cfg.Test.Setup) > 0 {
		if msg := r.runSideSteps(rctx, "setup", cfg.Test.Setup, true); msg != "" {
			for _, tr := range cfg.Transports {
				tr.Shutdown()
			}
			now := cfg.Clock()
			return &Result{State: StateAborted, Started: now, Ended: now, Snapshot: r.store.Snapshot(), AbortedBy: msg}, nil
		}
	}
	started := cfg.Clock()
	r.warmEnd = started.Add(cfg.Test.Warmup.D())
	var wg sync.WaitGroup
	for i, sc := range cfg.Test.Scenarios {
		if spec.IsWeightedFollower(cfg.Test, i) {
			continue // runs inside the leader's workload
		}
		wg.Add(1)
		go func(i int, sc spec.Scenario) {
			defer wg.Done()
			if sc.Workload.StartAfter.D() > 0 {
				select {
				case <-time.After(sc.Workload.StartAfter.D()):
				case <-rctx.Done():
					return
				}
			}
			sctx, scancel := context.WithCancel(rctx)
			defer scancel()
			if sc.Workload.Model == "open" {
				r.runOpen(sctx, scancel, sc, i)
			} else {
				r.runClosed(sctx, scancel, sc, i)
			}
		}(i, sc)
	}
	tickDone := make(chan struct{})
	go func() { r.ticker(started); close(tickDone) }()
	wg.Wait()
	ended := cfg.Clock()
	r.done.Store(true)
	<-tickDone
	if len(cfg.Test.Teardown) > 0 {
		// teardown cleans up after the run, so it also runs after an abort or a user stop
		tctx, tcancel := context.WithTimeout(context.Background(), 30*time.Second)
		if msg := r.runSideSteps(tctx, "teardown", cfg.Test.Teardown, false); msg != "" {
			r.notes = append(r.notes, msg)
		}
		tcancel()
	}
	for _, tr := range cfg.Transports {
		tr.Shutdown()
	}
	snap := r.store.Snapshot()
	res := &Result{State: StateDone, Started: started, Ended: ended, Snapshot: snap, Warmup: cfg.Test.Warmup.D()}
	res.ErrCauses = r.errCauses()
	for _, th := range cfg.Test.Thresholds {
		res.Thresholds = append(res.Thresholds, r.eval(snap, th))
	}
	res.Groups, res.Custom = r.ex.groupStats(), r.ex.customStats()
	res.Notes = append(append([]string{}, r.ex.noteList()...), r.notes...)
	if v, ok := r.abort.Load().(string); ok && v != "" {
		res.State, res.AbortedBy = StateAborted, v
		if k, ok := r.knee.Load().(KneeInfo); ok {
			kk := k
			res.Knee = &kk
		}
	} else if ctx.Err() != nil {
		res.AbortedBy = "stopped by user"
	}
	if cfg.OnTick != nil {
		cfg.OnTick(Tick{T: ended, Elapsed: ended.Sub(started), State: res.State, Total: snap.Total.Count, Dropped: snap.Total.Dropped})
	}
	return res, nil
}

// planned returns the nominal length of a workload.
func planned(w spec.Workload) time.Duration {
	if len(w.Stages) > 0 {
		var d time.Duration
		for _, s := range w.Stages {
			d += s.Duration.D()
		}
		return d
	}
	return w.Duration.D()
}

func checkPlan(cfg Config) error {
	for i, sc := range cfg.Test.Scenarios {
		w := sc.Workload
		if spec.IsWeightedFollower(cfg.Test, i) {
			if len(sc.Steps) == 0 {
				return fmt.Errorf("scenario %s has no steps", sc.Name)
			}
			continue
		}
		if w.Model != "open" && w.Model != "closed" && w.Model != "" {
			return fmt.Errorf("scenario %s: unknown workload model %q", sc.Name, w.Model)
		}
		if len(sc.Steps) == 0 {
			return fmt.Errorf("scenario %s has no steps", sc.Name)
		}
		if planned(w) == 0 && w.Iterations == 0 {
			return fmt.Errorf("scenario %s needs a duration, stages or iterations", sc.Name)
		}
	}
	// Caps are checked by safety.Check (flag-named). Run it again so a caller
	// that built Decision by hand cannot skip them.
	if safety.Check(cfg.Test, cfg.Options).Err() != nil && cfg.Decision.Err() == nil {
		return safety.Check(cfg.Test, cfg.Options).Err()
	}
	return nil
}

// counts reports whether a sample that started at t is kept: samples inside
// the warmup window are discarded.
func (r *runner) counts(t time.Time) bool { return !t.Before(r.warmEnd) }

func (r *runner) eval(snap metrics.Snapshot, th spec.Threshold) ThresholdResult {
	// Rates divide by the time the recorded samples cover. The wall clock
	// (snap.Taken) runs past the last sample through the graceful-stop tail,
	// which would make every rate look too low.
	end := snap.Taken
	if le := snap.LastEnd; !le.IsZero() && le.Before(end) {
		end = le
	}
	elapsed := end.Sub(snap.Started).Seconds() - r.cfg.Test.Warmup.D().Seconds()
	var res ThresholdResult
	if x, ok := r.ex.evalExtra(th, elapsed); ok {
		res = x
	} else {
		res = evalThreshold(snap, th, elapsed)
	}
	if r.done.Load() {
		res.Pending = false // a finished run is judged on whatever it produced
	}
	return res
}

func (r *runner) record(s metrics.Sample) {
	if !r.counts(s.Start) {
		return
	}
	r.store.Record(s)
	if s.Err == metrics.ErrNone || s.Err == metrics.ErrStatus || s.Err == metrics.ErrCheck {
		v := int64(s.Response())
		if v < 1000 {
			v = 1000
		}
		sv := int64(s.Service())
		if sv < 1000 {
			sv = 1000
		}
		r.ivMu.Lock()
		_ = r.iv.RecordValue(v)
		_ = r.ivSvc.RecordValue(sv)
		r.ivMu.Unlock()
	}
}

func (r *runner) setVUs(sc string, delta int64) {
	n := r.vus[sc].Add(delta)
	r.store.VUs(sc, int(n))
}

type vu struct {
	sess *proto.Session
	rng  *rand.Rand
}

func (r *runner) newVU(sc int) *vu {
	id := int(r.vuSeq.Add(1))
	jar, _ := cookiejar.New(nil)
	s := proto.NewSession(id, jar)
	for k, v := range r.cfg.Test.Vars {
		s.Vars[k] = v
	}
	for k, v := range r.shared {
		s.Vars[k] = v
	}
	return &vu{sess: s, rng: rand.New(rand.NewSource(r.seed + int64(id)*7919))}
}

func (r *runner) closeVU(v *vu) {
	for _, tr := range r.cfg.Transports {
		tr.Close(v.sess)
	}
}

// pick returns the scenario an iteration runs. With weights, the leader's
// iterations are shared out between the weighted scenarios.
func (r *runner) pick(sc spec.Scenario, v *vu) spec.Scenario {
	if len(r.mix) == 0 || sc.Name != r.leader {
		return sc
	}
	x := v.rng.Float64() * r.mix[len(r.mix)-1].cum
	picked := r.mix[len(r.mix)-1].sc
	for _, m := range r.mix {
		if x < m.cum {
			picked = m.sc
			break
		}
	}
	// The mix shares the leader's workload: pacing and graceful_stop come
	// from the leader, a follower contributes steps (and its name) only.
	picked.Pacing = r.leadSc.Pacing
	picked.GracefulStop = r.leadSc.GracefulStop
	return picked
}

// iterate runs one pass through a scenario's steps and returns whether every
// step succeeded. intended is the scheduled start of the first step. ctx is
// the scenario's context: it ends at the hard stop (graceful_stop) or when the
// run is cancelled.
func (r *runner) iterate(ctx context.Context, sc spec.Scenario, v *vu, intended time.Time) bool {
	sc = r.pick(sc, v)
	iterStart := r.cfg.Clock()
	counted := r.counts(iterStart)
	ok := true
	for k, val := range sc.Env {
		v.sess.Set(k, val)
	}
	for name, f := range r.cfg.Feeders {
		row, more := f.Next(v.sess.VU)
		if !more {
			return false
		}
		for k, val := range row {
			v.sess.Set(name+"."+k, val)
		}
	}
	// group (transaction) state: consecutive steps with the same group name
	var curGroup string
	var gSum time.Duration
	var gFailed bool
	flush := func() {
		if curGroup != "" && counted {
			r.ex.group(sc.Name, curGroup, gSum, gFailed)
		}
		curGroup, gSum, gFailed = "", 0, false
	}
	for i, st := range sc.Steps {
		if ctx.Err() != nil {
			return false
		}
		if st.Group != curGroup {
			flush()
			curGroup = st.Group
		}
		protoName := st.Protocol
		if protoName == "" {
			protoName = "http"
		}
		tr := r.cfg.Transports[protoName]
		if !r.lim.wait(ctx) {
			return false
		}
		rs, rerr := resolveStep(st, v, r.files)
		if rerr != nil {
			// an undefined variable or an unreadable body: fail the step, send nothing
			t0 := r.cfg.Clock()
			r.record(metrics.Sample{Scenario: sc.Name, Step: st.Name, Protocol: protoName, Intended: t0, Start: t0, End: t0, Err: metrics.ErrCheck})
			if counted {
				r.store.Check(false)
			}
			gFailed = true
			ok = false
			break
		}
		now := r.cfg.Clock()
		if tr == nil {
			r.record(metrics.Sample{Scenario: sc.Name, Step: st.Name, Protocol: protoName, Intended: now, Start: now, End: now, Err: metrics.ErrNetwork})
			gFailed = true
			ok = false
			break
		}
		resp := tr.Do(ctx, v.sess, r.cfg.Test.Target.BaseURL, rs)
		if resp.Err != metrics.ErrNone && resp.ErrMsg != "" {
			r.causes.LoadOrStore(resp.Err, resp.ErrMsg)
		}
		if ctx.Err() != nil && resp.Err != metrics.ErrNone {
			return false // cancelled mid-request: not a real failure, do not count it
		}
		smp := metrics.Sample{Scenario: sc.Name, Step: st.Name, Protocol: protoName, Start: resp.Start, End: resp.End,
			Status: resp.Status, BytesIn: resp.BytesIn, BytesOut: resp.BytesOut, Err: resp.Err}
		smp.Intended = resp.Start
		if i == 0 && !intended.IsZero() && intended.Before(resp.Start) {
			smp.Intended = intended
		}
		keep := r.counts(resp.Start)
		if resp.Err == metrics.ErrNone {
			pass, fail := runChecks(st, resp)
			if keep {
				for j := 0; j < pass; j++ {
					r.store.Check(true)
				}
				for j := 0; j < fail; j++ {
					r.store.Check(false)
				}
			}
			if fail > 0 {
				smp.Err = metrics.ErrCheck
				if resp.Status >= 400 {
					smp.Err = metrics.ErrStatus // label by what the server said, not by the check that noticed
				}
			} else if !hasStatusCheck(st) && resp.Status >= 400 {
				smp.Err = metrics.ErrStatus
			}
			if len(st.Extract) > 0 {
				if miss := applyExtracts(st, resp, v.sess); len(miss) > 0 && smp.Err == metrics.ErrNone {
					smp.Err = metrics.ErrCheck
					if keep {
						r.store.Check(false)
					}
				}
			}
			if keep {
				for _, rec := range st.Record {
					val, truth, found := recordValue(rec, resp)
					if !found {
						r.ex.note("metric %s: no readable value from %s %s in step %s", rec.Metric, rec.From, rec.Expr, st.Name)
						continue
					}
					r.ex.value(rec.Metric, val, truth)
				}
			}
		}
		r.record(smp)
		if curGroup != "" {
			if i == 0 || (i > 0 && sc.Steps[i-1].Group != curGroup) {
				gSum += smp.Response()
			} else {
				gSum += smp.Service()
			}
			if smp.Err != metrics.ErrNone {
				gFailed = true
			}
		}
		if smp.Err != metrics.ErrNone {
			ok = false
			break
		}
		th := sc.Think
		if st.Think != nil {
			th = *st.Think
		}
		if d := scenario.ThinkDuration(th, v.rng); d > 0 {
			if !sleep(ctx, d) {
				return false
			}
		}
	}
	flush()
	if counted {
		r.store.Iteration(sc.Name, ok)
	}
	if sc.Pacing > 0 {
		if rest := sc.Pacing.D() - r.cfg.Clock().Sub(iterStart); rest > 0 {
			sleep(ctx, rest)
		}
	}
	return ok
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// vuTarget returns the desired number of VUs at offset t for a closed workload.
func vuTarget(w spec.Workload, t time.Duration) (int, bool) {
	if len(w.Stages) == 0 {
		return w.VUs, t < w.Duration.D() || (w.Duration.D() == 0 && w.Iterations > 0)
	}
	prev, at := float64(w.VUs), time.Duration(0)
	for _, s := range w.Stages {
		if t < at+s.Duration.D() {
			f := 0.0
			if s.Duration.D() > 0 {
				f = float64(t-at) / float64(s.Duration.D())
			}
			return int(math.Round(prev + (s.Target-prev)*f)), true
		}
		prev, at = s.Target, at+s.Duration.D()
	}
	return 0, false
}

func (r *runner) runClosed(ctx context.Context, cancel context.CancelFunc, sc spec.Scenario, idx int) {
	w := sc.Workload
	start := r.cfg.Clock()
	var total atomic.Int64 // shared iteration counter
	type handle struct {
		stop chan struct{}
		done chan struct{}
	}
	var active []handle
	spawn := func() {
		h := handle{stop: make(chan struct{}), done: make(chan struct{})}
		active = append(active, h)
		r.setVUs(sc.Name, 1)
		go func() {
			defer close(h.done)
			defer r.setVUs(sc.Name, -1)
			v := r.newVU(idx)
			defer r.closeVU(v)
			own := 0
			var backoff time.Duration
			for {
				select {
				case <-h.stop:
					return
				case <-r.ctx.Done():
					return
				default:
				}
				if w.Iterations > 0 {
					if w.PerVU {
						if own >= w.Iterations {
							return
						}
					} else if total.Add(1) > int64(w.Iterations) {
						return
					}
				}
				own++
				at := r.cfg.Clock()
				if r.iterate(ctx, sc, v, at) {
					backoff = 0
				} else if r.cfg.Clock().Sub(at) < 100*time.Millisecond {
					// An iteration that fails instantly (refused connection, dead
					// host) would otherwise spin millions of times a second.
					// Back off 5ms doubling up to 1s; the failures are still counted.
					if backoff == 0 {
						backoff = 5 * time.Millisecond
					} else if backoff < time.Second {
						backoff *= 2
					}
					if !sleep(r.ctx, backoff) {
						return
					}
				}
			}
		}()
	}
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		elapsed := r.cfg.Clock().Sub(start)
		want, live := vuTarget(w, elapsed)
		if w.Iterations > 0 && len(w.Stages) == 0 && w.Duration.D() == 0 {
			live = true
		}
		if !live || r.ctx.Err() != nil {
			break
		}
		for len(active) < want {
			spawn()
		}
		for len(active) > want {
			h := active[len(active)-1]
			active = active[:len(active)-1]
			close(h.stop)
		}
		// fixed-iteration run ends when every VU has finished
		if w.Iterations > 0 && len(active) > 0 {
			allDone := true
			for _, h := range active {
				select {
				case <-h.done:
				default:
					allDone = false
				}
			}
			if allDone {
				break
			}
		}
		select {
		case <-tick.C:
		case <-r.ctx.Done():
		}
	}
	for _, h := range active {
		close(h.stop)
	}
	// graceful_stop: let running iterations finish, but only for that long
	if gs := sc.GracefulStop.D(); gs > 0 {
		t := time.AfterFunc(gs, cancel)
		defer t.Stop()
	}
	for _, h := range active {
		<-h.done
	}
}

// segment is one linear piece of an arrival-rate curve (per second).
type segment struct {
	dur        time.Duration
	r0, r1     float64
	startCount float64
}

func buildSegments(w spec.Workload) []segment {
	unit := w.TimeUnit.D()
	if unit <= 0 {
		unit = time.Second
	}
	per := func(x float64) float64 { return x / unit.Seconds() }
	if len(w.Stages) == 0 {
		return []segment{{dur: w.Duration.D(), r0: per(w.Rate), r1: per(w.Rate)}}
	}
	var segs []segment
	prev, cum := per(w.Rate), 0.0
	for _, s := range w.Stages {
		t := per(s.Target)
		segs = append(segs, segment{dur: s.Duration.D(), r0: prev, r1: t, startCount: cum})
		cum += (prev + t) / 2 * s.Duration.D().Seconds()
		prev = t
	}
	return segs
}

// nextArrival returns the offset of the k-th arrival (k starts at 1).
func nextArrival(segs []segment, k int, phase float64) (time.Duration, bool) {
	var at time.Duration
	kf := float64(k) - phase
	for _, s := range segs {
		d := s.dur.Seconds()
		end := s.startCount + (s.r0+s.r1)/2*d
		if kf <= end+1e-9 {
			need := kf - s.startCount
			a := (s.r1 - s.r0) / (2 * d)
			b := s.r0
			var u float64
			if math.Abs(a) < 1e-12 {
				if b <= 0 {
					at += s.dur
					continue
				}
				u = need / b
			} else {
				disc := b*b + 4*a*need
				if disc < 0 {
					at += s.dur
					continue
				}
				sq := math.Sqrt(disc)
				u1, u2 := (-b+sq)/(2*a), (-b-sq)/(2*a)
				u = math.Inf(1)
				for _, c := range []float64{u1, u2} {
					if c >= -1e-9 && c < u {
						u = c
					}
				}
			}
			if u < 0 {
				u = 0
			}
			if u > d {
				u = d
			}
			return at + time.Duration(u*float64(time.Second)), true
		}
		at += s.dur
	}
	return 0, false
}

func (r *runner) runOpen(ctx context.Context, cancel context.CancelFunc, sc spec.Scenario, idx int) {
	w := sc.Workload
	segs := buildSegments(w)
	phase := w.ArrivalPhase
	if math.IsNaN(phase) || phase < 0 {
		phase = 0
	}
	phase = math.Min(phase, 0.999999)
	maxVUs := w.VUPool
	if maxVUs == 0 {
		maxVUs = w.PreallocVUs
		if maxVUs < 100 {
			maxVUs = 100
		}
	}
	if c := r.cfg.Decision.Effective.MaxVUs; c > 0 && maxVUs > c {
		maxVUs = c
	}
	idle := make(chan *vu, maxVUs)
	var created int
	var inflight sync.WaitGroup
	for i := 0; i < w.PreallocVUs && i < maxVUs; i++ {
		idle <- r.newVU(idx)
		created++
	}
	start := r.cfg.Clock()
	for k := 1; ; k++ {
		if w.Iterations > 0 && k > w.Iterations {
			break
		}
		off, ok := nextArrival(segs, k, phase)
		if !ok {
			break
		}
		intended := start.Add(off)
		if wait := intended.Sub(r.cfg.Clock()); wait > 0 {
			if !sleep(r.ctx, wait) {
				break
			}
		}
		if r.ctx.Err() != nil {
			break
		}
		var v *vu
		select {
		case v = <-idle:
		default:
			if created < maxVUs {
				v = r.newVU(idx)
				created++
			}
		}
		if v == nil {
			now := r.cfg.Clock()
			first := sc.Steps[0].Name
			r.record(metrics.Sample{Scenario: sc.Name, Step: first, Intended: intended, Start: now, End: now, Err: metrics.ErrDropped})
			continue
		}
		inflight.Add(1)
		r.setVUs(sc.Name, 1)
		go func(v *vu, intended time.Time) {
			defer inflight.Done()
			defer r.setVUs(sc.Name, -1)
			r.iterate(ctx, sc, v, intended)
			idle <- v
		}(v, intended)
	}
	if gs := sc.GracefulStop.D(); gs > 0 {
		t := time.AfterFunc(gs, cancel)
		defer t.Stop()
	}
	inflight.Wait()
	close(idle)
	for v := range idle {
		r.closeVU(v)
	}
}

// ticker publishes a Tick about once per second and enforces abort thresholds.
func (r *runner) ticker(started time.Time) {
	if r.cfg.OnTick == nil && !hasAbort(r.cfg.Test) {
		return
	}
	t := time.NewTicker(time.Second)
	defer t.Stop()
	var lastCount, lastFailed, lastDropped int64
	last := started
	for {
		select {
		case <-t.C:
		case <-r.ctx.Done():
			if r.done.Load() {
				return
			}
			return
		}
		if r.done.Load() {
			return
		}
		now := r.cfg.Clock()
		snap := r.store.Snapshot()
		dt := now.Sub(last).Seconds()
		if dt <= 0 {
			dt = 1
		}
		dc, df := snap.Total.Count-lastCount, snap.Total.Failed-lastFailed
		dDropped := snap.Total.Dropped - lastDropped
		last, lastCount, lastFailed, lastDropped = now, snap.Total.Count, snap.Total.Failed, snap.Total.Dropped
		r.ivMu.Lock()
		var p50, p95, p99, p999, p95s int64
		if r.iv.TotalCount() > 0 {
			p50, p95, p99 = r.iv.ValueAtQuantile(50), r.iv.ValueAtQuantile(95), r.iv.ValueAtQuantile(99)
			p999 = r.iv.ValueAtQuantile(99.9)
		}
		if r.ivSvc.TotalCount() > 0 {
			p95s = r.ivSvc.ValueAtQuantile(95)
		}
		r.iv.Reset()
		r.ivSvc.Reset()
		r.ivMu.Unlock()
		vus := 0
		for _, c := range r.vus {
			vus += int(c.Load())
		}
		errPct := 0.0
		if dc > 0 {
			errPct = 100 * float64(df) / float64(dc)
		}
		genCPU, genRSS, genFDs, genGR, genSat, genWhy := r.gen.update(dDropped)
		if r.cfg.OnTick != nil {
			r.cfg.OnTick(Tick{T: now, Elapsed: now.Sub(started), State: StateRunning, VUs: vus, RPS: float64(dc) / dt, ErrPct: errPct,
				P50: time.Duration(p50), P95: time.Duration(p95), P99: time.Duration(p99), P999: time.Duration(p999), P95Service: time.Duration(p95s),
				Total: snap.Total.Count, Dropped: snap.Total.Dropped,
				GenCPU: genCPU, GenRSSMB: genRSS, GenFDs: genFDs, GenGoroutines: genGR, Saturated: genSat, SaturateReason: genWhy})
		}
		if snap.Total.Count >= 20 {
			for _, th := range r.cfg.Test.Thresholds {
				if th.AbortOn {
					if res := r.eval(snap, th); !res.Pass && !res.NoData && !res.Pending {
						desc := describeThreshold(th)
						kvus := vus
						if kvus == 0 && len(snap.Points) > 0 {
							kvus = snap.Points[len(snap.Points)-1].VUs // open-model VUs are transient: take the second's peak
						}
						r.knee.Store(KneeInfo{Rate: float64(dc) / dt, VUs: kvus, At: now.Sub(started), Threshold: desc})
						r.abort.Store(fmt.Sprintf("%s (actual %.4g%s)", desc, res.Actual, res.Unit))
						r.cancel()
						return
					}
				}
			}
		}
	}
}

func hasAbort(t *spec.Test) bool {
	for _, th := range t.Thresholds {
		if th.AbortOn {
			return true
		}
	}
	return false
}

// errCauses returns the first message seen for each kind of transport error.
func (r *runner) errCauses() map[string]string {
	var out map[string]string
	r.causes.Range(func(k, v any) bool {
		if out == nil {
			out = map[string]string{}
		}
		out[string(k.(metrics.ErrKind))] = v.(string)
		return true
	})
	return out
}
