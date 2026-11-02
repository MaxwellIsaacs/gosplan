package driver

import (
	"context"
	"time"

	"forgejo.local/max/nightrunner/internal/core"
	"forgejo.local/max/nightrunner/internal/state"
)

// heartbeatInterval is the minimum spacing of heartbeat writes per lease.
const heartbeatInterval = time.Second

// Supervisor watches one handle: heartbeat on each line, stall kill.
type Supervisor struct {
	Store        *state.Store
	StallTimeout time.Duration     // 0 = core.StallTimeout
	OnLine       func(line []byte) // optional, called for every line, in order
	Now          func() time.Time  // optional

	// heartbeat overrides Store.Heartbeat (tests count calls).
	heartbeat func(ctx context.Context, ref core.AttemptRef, at time.Time) error
}

// Run consumes h.Lines() until it closes, writes heartbeats for ref's lease
// (at most one per second), kills the group after StallTimeout with no line,
// and returns h.Wait() with Stalled set when it killed for inactivity.
//
// Heartbeats are written by their own goroutine: a write waiting on a
// locked nr.db (busy_timeout) never stalls reading the worker's stdout. A
// beat due while the previous one is still being written is dropped.
func (s *Supervisor) Run(ctx context.Context, ref core.AttemptRef, h core.Handle) core.Exit {
	timeout := s.StallTimeout
	if timeout <= 0 {
		timeout = core.StallTimeout
	}
	now := s.Now
	if now == nil {
		now = time.Now
	}
	beat := s.heartbeat
	if beat == nil && s.Store != nil {
		beat = s.Store.Heartbeat
	}

	beats := make(chan time.Time, 1)
	defer close(beats)
	if beat != nil {
		go func() {
			for t := range beats {
				_ = beat(ctx, ref, t)
			}
		}()
	}

	stalled := false
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var lastBeat time.Time
	lines := h.Lines()
loop:
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				break loop
			}
			if s.OnLine != nil {
				s.OnLine(line)
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(timeout)
			if t := now(); beat != nil && (lastBeat.IsZero() || t.Sub(lastBeat) >= heartbeatInterval) {
				lastBeat = t
				select {
				case beats <- t:
				default:
				}
			}
		case <-timer.C:
			stalled = true
			if m, ok := h.(interface{ markStalled() }); ok {
				m.markStalled()
			}
			_ = h.Kill()
			break loop
		}
	}
	e := h.Wait()
	if stalled {
		e.Stalled = true
		e.Killed = false
	}
	return e
}
