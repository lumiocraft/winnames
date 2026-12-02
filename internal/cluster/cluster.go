// Package cluster runs one test across several worker processes and merges
// what they measure.
//
// Workers listen, the coordinator dials them: a worker opens no connection
// except to the target the test names, and a coordinator that goes quiet makes
// its workers stop. Every worker applies the safety rules itself, so a
// compromised or careless coordinator cannot push a worker past its own caps
// or onto a host it does not allow. Latency histograms are merged bucket by
// bucket (never averaged), so merged percentiles equal what one machine
// measuring everything would have recorded.
package cluster

import (
	"context"
	"errors"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/spec"
)

var ErrNotImplemented = errors.New("not implemented")

// Coordinator runs a test on the given workers (base URLs) and returns the
// merged result. onTick is called about once a second with the merged live view.
type Coordinator interface {
	Run(ctx context.Context, t *spec.Test, workers []string, onTick func(engine.Tick)) (*engine.Result, error)
}

// Worker serves one coordinator at a time until ctx ends.
type Worker interface {
	Serve(ctx context.Context, addr, token string) error
}
