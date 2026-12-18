// Package wake tells the bridge when its computer wakes from sleep. A
// connection open when the computer went to sleep is usually dead when it
// wakes, but nothing says so until a timeout runs out, and that timeout is
// timed on the monotonic clock, which stood still while the computer slept.
// Whatever holds a connection subscribes and starts over at once.
//
// The check needs no help from the system: Go's monotonic clock does not
// advance during suspend on Linux and macOS while the wall clock does, so a
// wall-clock step past the monotonic one between two ticks is a sleep. Where
// the monotonic clock does count suspend (Windows), a tick that arrives far
// later than it was due is one too.
package wake

import (
	"context"
	"sync"
	"time"
)

const (
	// Interval is how often Run looks at the clocks; a wake is noticed
	// within about this long.
	Interval = 2 * time.Second
	// threshold is how far the clocks may drift apart, or a tick come
	// late, before it counts as a sleep: well past scheduling delay and
	// the small steps clock sync makes.
	threshold = 5 * time.Second
)

// Watcher notices sleeps and tells its subscribers. A nil *Watcher never
// tells anyone, so code that may run without one needs no check.
type Watcher struct {
	mu          sync.Mutex
	subscribers map[chan struct{}]struct{}
	// last is the previous tick, with its monotonic reading.
	last time.Time
}

// New is a Watcher; Run starts it watching.
func New() *Watcher {
	return &Watcher{subscribers: map[chan struct{}]struct{}{}}
}

// Run watches the clocks until ctx ends.
func (w *Watcher) Run(ctx context.Context) {
	if w == nil {
		return
	}
	w.check()
	ticker := time.NewTicker(Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.check()
		}
	}
}

// check compares this tick to the last and tells the subscribers when the
// computer slept in between.
func (w *Watcher) check() {
	now := time.Now()
	w.mu.Lock()
	last := w.last
	w.last = now
	w.mu.Unlock()
	if last.IsZero() {
		return
	}
	// Sub uses the monotonic readings; Round(0) drops them.
	if slept(now.Sub(last), now.Round(0).Sub(last.Round(0))) {
		w.Woke()
	}
}

// slept reports whether a tick that came monotonic after the last one on
// the monotonic clock, and wall after it on the wall clock, spans a sleep.
func slept(monotonic, wall time.Duration) bool {
	return wall-monotonic >= threshold || monotonic >= Interval+threshold
}

// Woke tells every subscriber the computer woke. Run calls it; a system
// notice of a wake may too.
func (w *Watcher) Woke() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for subscriber := range w.subscribers {
		// One pending wake is as good as several.
		select {
		case subscriber <- struct{}{}:
		default:
		}
	}
}

// Subscribe returns a channel that receives after each wake, and the
// function that stops it. On a nil Watcher the channel never receives.
func (w *Watcher) Subscribe() (<-chan struct{}, func()) {
	if w == nil {
		return nil, func() {}
	}
	subscriber := make(chan struct{}, 1)
	w.mu.Lock()
	w.subscribers[subscriber] = struct{}{}
	w.mu.Unlock()
	return subscriber, func() {
		w.mu.Lock()
		delete(w.subscribers, subscriber)
		w.mu.Unlock()
	}
}
