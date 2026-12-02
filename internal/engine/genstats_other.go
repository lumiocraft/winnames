//go:build !linux

package engine

// Non-linux platforms report what the runtime knows; CPU and fd saturation
// rules stay quiet, the scheduler-behind rule still works.

func realGenSample() genSample {
	return runtimeSample()
}
