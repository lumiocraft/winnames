package engine

import (
	"context"
	"fmt"
	"math/rand"
	"net/http/cookiejar"
	"strconv"

	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/spec"
)

// runSideSteps runs setup or teardown steps once, in order, with one session.
// Their requests are not counted in the load metrics. It returns "" on
// success or a message naming the first step that failed. When keep is true
// the variables the steps extract are shared with every VU.
func (r *runner) runSideSteps(ctx context.Context, label string, steps []spec.Step, keep bool) string {
	jar, _ := cookiejar.New(nil)
	sess := proto.NewSession(0, jar)
	for k, v := range r.cfg.Test.Vars {
		sess.Vars[k] = v
	}
	for k, v := range r.shared {
		sess.Vars[k] = v
	}
	defer func() {
		for _, tr := range r.cfg.Transports {
			tr.Close(sess)
		}
	}()
	for _, st := range steps {
		if ctx.Err() != nil {
			return fmt.Sprintf("%s stopped before step %s", label, st.Name)
		}
		name := st.Protocol
		if name == "" {
			name = "http"
		}
		tr := r.cfg.Transports[name]
		if tr == nil {
			return fmt.Sprintf("%s step %s: no %s transport", label, st.Name, name)
		}
		if !r.lim.wait(ctx) {
			return fmt.Sprintf("%s stopped before step %s", label, st.Name)
		}
		v := &vu{sess: sess, rng: rand.New(rand.NewSource(r.seed + 7919))}
		rs, rerr := resolveStep(st, v, r.files)
		if rerr != nil {
			return fmt.Sprintf("%s step %s failed: %v", label, st.Name, rerr)
		}
		resp := tr.Do(ctx, sess, r.cfg.Test.Target.BaseURL, rs)
		if resp.Err != metrics.ErrNone {
			return fmt.Sprintf("%s step %s failed: %s %s", label, st.Name, resp.Err, resp.ErrMsg)
		}
		_, fail := runChecks(st, resp)
		if fail > 0 {
			return fmt.Sprintf("%s step %s failed: %d check(s) did not pass (status %d)", label, st.Name, fail, resp.Status)
		}
		if !hasStatusCheck(st) && resp.Status >= 400 {
			return fmt.Sprintf("%s step %s failed: status %s", label, st.Name, strconv.Itoa(resp.Status))
		}
		if miss := applyExtracts(st, resp, sess); len(miss) > 0 {
			return fmt.Sprintf("%s step %s failed: required extract %v found nothing", label, st.Name, miss)
		}
	}
	if keep {
		for k, v := range sess.Vars {
			if _, base := r.cfg.Test.Vars[k]; !base || v != r.cfg.Test.Vars[k] {
				r.shared[k] = v
			}
		}
	}
	return ""
}
