//go:build linux

package engine

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Linux reads /proc for CPU and file descriptors.

var (
	procMu   sync.Mutex
	lastProc float64   // cumulative CPU seconds
	lastWall time.Time // when lastProc was read
	cores    = float64(runtime.NumCPU())
)

// procCPUSeconds returns the process's cumulative CPU time (user+system)
// in seconds, from /proc/self/stat.
func procCPUSeconds() float64 {
	b, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return -1
	}
	// Field 2 is the comm in parens and may contain spaces; the rest is
	// space-separated, utime is field 14, stime 15 (1-based).
	i := strings.LastIndexByte(string(b), ')')
	if i < 0 {
		return -1
	}
	f := strings.Fields(string(b)[i+1:])
	if len(f) < 13 {
		return -1
	}
	utime, err1 := strconv.ParseInt(f[11], 10, 64) // field 14 overall
	stime, err2 := strconv.ParseInt(f[12], 10, 64) // field 15 overall
	if err1 != nil || err2 != nil {
		return -1
	}
	return float64(utime+stime) / 100 // CLK_TCK is 100 on every supported linux
}

// fdUsage counts open descriptors and reads the soft limit.
func fdUsage() (n int, soft int64) {
	ents, err := os.ReadDir("/proc/self/fd")
	if err == nil {
		n = len(ents)
	} else {
		n = -1
	}
	if b, err := os.ReadFile("/proc/self/limits"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "Max open files") {
				f := strings.Fields(line)
				if len(f) >= 4 {
					soft, _ = strconv.ParseInt(f[3], 10, 64)
				}
			}
		}
	}
	return n, soft
}

func realGenSample() genSample {
	s := runtimeSample()
	fds, soft := fdUsage()
	s.fds, s.fdSoft = fds, soft
	procMu.Lock()
	defer procMu.Unlock()
	now := time.Now()
	cur := procCPUSeconds()
	if cur >= 0 && lastProc >= 0 && now.Sub(lastWall) > 0 {
		dCPU := cur - lastProc
		dWall := now.Sub(lastWall).Seconds()
		s.cpuPct = 100 * dCPU / dWall / cores
		if s.cpuPct > 100 {
			s.cpuPct = 100
		}
	}
	lastProc, lastWall = cur, now
	return s
}
