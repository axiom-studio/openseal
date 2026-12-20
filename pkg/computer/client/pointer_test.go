package client

import (
	"context"
	"image"
	"testing"

	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// trackedPointer is the real pointer: where the last move put it.
type trackedPointer struct {
	*fakeDesktop
	at image.Point
}

func (p *trackedPointer) MoveTo(ctx context.Context, at image.Point) error {
	p.at = at
	return p.fakeDesktop.MoveTo(ctx, at)
}

func (p *trackedPointer) Position(context.Context) (image.Point, error) { return p.at, nil }

func newPointerScreen() (*screenControl, *trackedPointer) {
	fake := &fakeDesktop{displays: []desktop.Display{{Bounds: image.Rect(0, 0, 1024, 640), Primary: true}}}
	pointer := &trackedPointer{fakeDesktop: fake, at: image.Pt(5, 5)}
	return newScreenControl(func() (Desktop, error) {
		return Desktop{Screen: fake, Input: pointer, Cursor: pointer}, nil
	}, nil), pointer
}

func runPointerCall(t *testing.T, s *screenControl, run, op string, args string) {
	t.Helper()
	if result := s.execute(t.Context(), bridge.Call{ID: "c", Run: run, Op: op, Args: []byte(args)}); !result.OK {
		t.Fatalf("%s = %+v", op, result.Error)
	}
}

// The pointer stays where the run clicked, so the keys after the click go
// there too, and goes back where the person had it as the run's steps end.
func TestPointerStaysWithTheRunUntilItsStepsEnd(t *testing.T) {
	s, pointer := newPointerScreen()
	runPointerCall(t, s, "r1", workspace.OpClick, `{"x":100,"y":200}`)
	runPointerCall(t, s, "r1", workspace.OpKey, `{"keys":"x"}`)
	runPointerCall(t, s, "r1", workspace.OpClick, `{"x":300,"y":400}`)
	pointer.took(t,
		"move 100,200", "button 0 true 1", "button 0 false 1", "key x true", "key x false",
		"move 300,400", "button 0 true 1", "button 0 false 1")
	if err := (&Executor{screen: s}).GiveBack(t.Context(), "another run"); err != nil || pointer.at != image.Pt(300, 400) {
		t.Fatalf("another run's end moved the pointer to %v (%v)", pointer.at, err)
	}
	if err := (&Executor{screen: s}).GiveBack(t.Context(), "r1"); err != nil || pointer.at != image.Pt(5, 5) {
		t.Fatalf("pointer after the run = %v (%v), want 5,5", pointer.at, err)
	}
}

// A pointer the person moved while the run had it is theirs: the run's end
// leaves it where they put it.
func TestPointerThePersonMovedStaysTheirs(t *testing.T) {
	s, pointer := newPointerScreen()
	runPointerCall(t, s, "r1", workspace.OpClick, `{"x":100,"y":200}`)
	pointer.at = image.Pt(700, 50)
	if err := (&Executor{screen: s}).GiveBack(t.Context(), "r1"); err != nil || pointer.at != image.Pt(700, 50) {
		t.Fatalf("pointer = %v (%v), want the person's 700,50", pointer.at, err)
	}
}
