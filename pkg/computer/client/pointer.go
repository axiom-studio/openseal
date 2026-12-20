package client

import (
	"context"
	"fmt"
	"image"
	"time"

	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

// The person's pointer is theirs, lent to a run while its steps last: an
// action that needs the real pointer borrows it and leaves it where it
// acted, so keys that follow go where the agent works (apps such as
// Blender send keys to the part of the window under the pointer). The
// next action carries on from there. It goes back where the person had it
// when the run's steps end (Executor.GiveBack), and is theirs at once
// when they move it. The agent's own pointer (AgentPointer) shows where
// the agent acts.

// Cursor says where the person's own pointer is, in screen coordinates.
type Cursor interface {
	Position(ctx context.Context) (image.Point, error)
}

// Clicker clicks at a point without moving the person's pointer, such as
// macOS posting the click to the app whose window is there. ClickAt fails
// with an error wrapping desktop.ErrNoAction when it can't for that point;
// the bridge then borrows the real pointer. Held modifiers apply.
type Clicker interface {
	ClickAt(ctx context.Context, at image.Point, button desktop.Button, clicks int) error
}

// AgentPointer shows the agent's own pointer, apart from the person's: it
// goes to where each action lands and stays there between actions. It
// only draws: both methods return at once and no action waits for it.
type AgentPointer interface {
	// PointAt shows the agent's pointer going to at, in screen coordinates.
	PointAt(ctx context.Context, at image.Point)
	// Press shows a button pressed or released where it points.
	Press(down bool)
}

// nearPointer is how far, in screen coordinates, the pointer may read from
// where the bridge put it and still count as not moved: compositors that
// place the pointer in scaled logical pixels round it.
const nearPointer = 8

// lent is the person's pointer while a run has it: home is where it was
// before, to put back as the run's steps end, at is where the run's last
// action left it, and run is the run (bridge.Call.Run).
type lent struct {
	home, at image.Point
	run      string
}

// errPersonActed is an action the person interrupted by moving their
// pointer while the agent had it. The agent carries on: it checks the
// screen and tries again.
var errPersonActed = callError(bridge.ErrorCancelled,
	"The person moved the mouse during this action, so it may have missed. "+
		"Check the screen and try again.")

// home is where the person's pointer goes back to after the agent borrows
// it, and where it is now; ok is false when this computer can't say, and
// the pointer then stays where the action leaves it.
func (s *screenControl) home(ctx context.Context) (home, now image.Point, ok bool) {
	if s.desktop.Cursor == nil {
		return image.Point{}, image.Point{}, false
	}
	now, err := s.desktop.Cursor.Position(ctx)
	if err != nil {
		fmt.Fprintln(s.log, "screen: can't tell where the person's pointer is, so it isn't put back:", err)
		return image.Point{}, image.Point{}, false
	}
	if l := s.lent; l != nil && near(now, l.at) {
		return l.home, now, true
	}
	return now, now, true
}

// withPointer borrows the person's pointer for do: moves it to at and runs
// do, which leaves it at end, where it stays lent to the run (giveBack).
// When the person moved it meanwhile, it stays theirs: it isn't lent and
// the action fails as interrupted, for the agent to retry.
func (s *screenControl) withPointer(ctx context.Context, at, end image.Point, do func() error) error {
	home, before, ok := s.home(ctx)
	s.lent = nil
	if err := s.desktop.Input.MoveTo(ctx, at); err != nil {
		return err
	}
	err := do()
	if !ok {
		return err
	}
	// A read that still shows where the pointer was before is a backend
	// that hasn't caught up with the move, not the person. A drag is not
	// checked: the app under it may move the pointer itself while the
	// button is held (Blender wraps it around the window to grab without
	// limit), which would read as the person moving it.
	if at == end {
		if after, readErr := s.desktop.Cursor.Position(ctx); readErr == nil && !near(after, end) && !near(after, before) {
			return errPersonActed
		}
	}
	s.lent = &lent{home: home, at: end, run: s.caller}
	return err
}

// giveBack puts the person's pointer back where they had it, when run has
// it and it is still where the run left it; a pointer the person moved
// since is theirs already and stays. s.mu is held.
func (s *screenControl) giveBack(ctx context.Context, run string) error {
	l := s.lent
	if l == nil || l.run != run || s.desktop.Cursor == nil || s.desktop.Input == nil {
		return nil
	}
	s.lent = nil
	now, err := s.desktop.Cursor.Position(ctx)
	if err != nil || !near(now, l.at) {
		return err
	}
	return s.desktop.Input.MoveTo(context.WithoutCancel(ctx), l.home)
}

// pointAt shows the agent's pointer going to at.
func (s *screenControl) pointAt(ctx context.Context, at image.Point) {
	if s.desktop.Pointer != nil {
		s.desktop.Pointer.PointAt(ctx, at)
	}
}

// pointPress shows a press of the agent's pointer.
func (s *screenControl) pointPress(down bool) {
	if s.desktop.Pointer != nil {
		s.desktop.Pointer.Press(down)
	}
}

func near(a, b image.Point) bool {
	d := a.Sub(b)
	return d.X >= -nearPointer && d.X <= nearPointer && d.Y >= -nearPointer && d.Y <= nearPointer
}

// logClick logs how a click went, by the pointer-free clicker or the
// person's pointer, and how long it took.
func (s *screenControl) logClick(how string, started time.Time) {
	if s.log != nil {
		fmt.Fprintf(s.log, "click: by %s in %s\n", how, time.Since(started).Round(time.Millisecond))
	}
}
