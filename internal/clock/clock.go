// Package clock abstracts the local clock so time-dependent logic can be tested
// without waiting for real time to pass.
//
// A deliberate scope note: this is the *local* clock, and it is only ever used
// for durations — poll intervals, backoff, timeouts. It is never used to decide
// whether a release is eligible. That decision keys off the release server's
// Date header (see updater.Evaluate), because a client's own clock may be
// wrong and must not be able to release an embargoed version early.
package clock

import (
	"context"
	"sync"
	"time"
)

// Clock is the subset of time this program depends on.
type Clock interface {
	Now() time.Time
	// Sleep waits for d or until ctx is done, returning ctx.Err() if
	// interrupted. Returning the context error rather than a bool keeps callers
	// from having to invent their own convention for "we were cancelled".
	Sleep(ctx context.Context, d time.Duration) error
}

// Real is the system clock.
type Real struct{}

func (Real) Now() time.Time { return time.Now() }

func (Real) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Fake is a Clock that advances only when told, and whose Sleep returns
// immediately after advancing. Loop tests therefore run at full speed while
// still asserting on the exact intervals that were requested.
type Fake struct {
	mu     sync.Mutex
	now    time.Time
	slept  []time.Duration
	onWake func(int) error
}

// NewFake returns a Fake starting at now.
func NewFake(now time.Time) *Fake { return &Fake{now: now} }

func (f *Fake) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

// Sleep advances the clock by d and returns immediately.
func (f *Fake) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	f.mu.Lock()
	f.now = f.now.Add(d)
	f.slept = append(f.slept, d)
	n := len(f.slept)
	hook := f.onWake
	f.mu.Unlock()

	if hook != nil {
		if err := hook(n); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// OnWake registers a hook called after each Sleep with the number of sleeps so
// far. Returning an error from it makes that Sleep fail, which is how a test
// stops a loop after a set number of iterations.
func (f *Fake) OnWake(hook func(n int) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onWake = hook
}

// Slept returns the durations passed to Sleep, in order.
func (f *Fake) Slept() []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Duration(nil), f.slept...)
}
