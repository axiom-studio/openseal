package client

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/runtime/steptiming"
)

// The accessibility tree answers over a bus every app shares (AT-SPI's
// D-Bus on Linux), and one app that stops reading its messages can stall
// it for everyone. So each use of it has a short budget, and once one ran
// out the tree rests for a while and nothing waits on it: reads fall back
// to the text recognized in a screenshot, clicks to the pointer.
const (
	// treeBudget bounds one read of the tree; a large tree read on a
	// healthy bus comes back cut short (Truncated) rather than failing.
	treeBudget = 400 * time.Millisecond
	// elementBudget bounds finding and acting on one element.
	elementBudget = 300 * time.Millisecond
	// accessRest is how long the tree rests after a use ran out of time.
	accessRest = 30 * time.Second
)

// errAccessSlow is a use of the tree that ran out of its budget, or one
// skipped while the tree rests after that.
var errAccessSlow = errors.New("the accessibility tree is not answering in time (another app may be holding up the accessibility bus)")

// accessGate is a rest of the tree: closed for accessRest after a use
// ran out of time. Reads and element actions rest apart, since a tree that
// still reads in time finds what to click with the pointer.
type accessGate struct {
	mu    sync.Mutex
	until time.Time
}

func (g *accessGate) resting(now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return now.Before(g.until)
}

func (g *accessGate) rest(now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.until = now.Add(accessRest)
}

// tree reads the accessibility tree within treeBudget. A read that runs
// out of time is left behind (it only reads) and the tree rests.
func (s *screenControl) tree(ctx context.Context, screen bool, maxNodes int) (desktop.Tree, error) {
	if s.desktop.Reader == nil {
		return desktop.Tree{}, unsupported("no accessibility tree")
	}
	if s.reads.resting(time.Now()) {
		return desktop.Tree{}, errAccessSlow
	}
	defer steptiming.Since(ctx, "accessibility", time.Now())
	limited, cancel := context.WithTimeout(ctx, treeBudget)
	defer cancel()
	type read struct {
		tree desktop.Tree
		err  error
	}
	done := make(chan read, 1)
	go func() {
		tree, err := s.desktop.Reader.Tree(limited, screen, maxNodes)
		done <- read{tree, err}
	}()
	select {
	case got := <-done:
		if got.err != nil && limited.Err() != nil && ctx.Err() == nil {
			s.reads.rest(time.Now())
			return desktop.Tree{}, errAccessSlow
		}
		return got.tree, got.err
	case <-limited.Done():
		if ctx.Err() != nil {
			return desktop.Tree{}, ctx.Err()
		}
		s.reads.rest(time.Now())
		return desktop.Tree{}, errAccessSlow
	}
}

// onElement acts on node through accessibility within elementBudget. It
// waits for act to return, since an action asked for is done and the
// pointer must not do it again; act ends at the budget's deadline. Out of
// time, or while the tree rests, it fails with desktop.ErrNoAction so the
// caller uses the pointer or the keyboard.
func (s *screenControl) onElement(ctx context.Context, act func(context.Context, desktop.Node) error, node desktop.Node) error {
	if s.acts.resting(time.Now()) {
		return fmt.Errorf("%w: %v", desktop.ErrNoAction, errAccessSlow)
	}
	defer steptiming.Since(ctx, "accessibility", time.Now())
	limited, cancel := context.WithTimeout(ctx, elementBudget)
	defer cancel()
	err := act(limited, node)
	if err != nil && limited.Err() != nil && ctx.Err() == nil {
		s.acts.rest(time.Now())
		return fmt.Errorf("%w: %v", desktop.ErrNoAction, errAccessSlow)
	}
	return err
}

// logClick logs how a click went: through accessibility, the pointer-free
// clicker or the person's pointer, and how long it took.
func (s *screenControl) logClick(how string, started time.Time) {
	if s.log != nil {
		fmt.Fprintf(s.log, "click: by %s in %s\n", how, time.Since(started).Round(time.Millisecond))
	}
}

// logClickFallback logs an accessibility click that fell back to the
// pointer, and why.
func (s *screenControl) logClickFallback(err error, started time.Time) {
	if s.log != nil {
		fmt.Fprintf(s.log, "click: accessibility gave up after %s (%v); using the pointer\n", time.Since(started).Round(time.Millisecond), err)
	}
}
