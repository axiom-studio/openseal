package client

import (
	"context"
	"encoding/json"
	"image"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// jammedReader is an accessibility tree that never answers until ctx ends,
// as when another app holds up the bus.
type jammedReader struct {
	mu    sync.Mutex
	reads int
}

func (r *jammedReader) Tree(ctx context.Context, _ bool, _ int) (desktop.Tree, error) {
	r.mu.Lock()
	r.reads++
	r.mu.Unlock()
	<-ctx.Done()
	return desktop.Tree{}, ctx.Err()
}

func (r *jammedReader) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reads
}

// read_screen on a jammed tree answers within its budget with the text
// recognized in a picture of the screen, and later reads skip the tree.
func TestReadScreenFallsBackToOCRWhenTheTreeDoesNotAnswer(t *testing.T) {
	ocr := &fakeOCR{lines: []desktop.TextLine{{Text: "Ranjan Kumar", Bounds: image.Rect(200, 100, 600, 140)}}}
	fake := &fakeDesktop{displays: []desktop.Display{{Bounds: image.Rect(0, 0, 2048, 1280), Primary: true}}}
	reader := &jammedReader{}
	s := newScreenControl(func() (Desktop, error) { return Desktop{Screen: fake, Input: fake, Reader: reader, Text: ocr}, nil }, nil)
	for i := 0; i < 2; i++ {
		started := time.Now()
		result := desktopCall(t, s, workspace.OpReadScreen, map[string]any{})
		if took := time.Since(started); took > treeBudget+time.Second {
			t.Fatalf("read %d took %s; want it within the tree's budget", i, took)
		}
		if !result.OK {
			t.Fatalf("read %d: %+v", i, result.Error)
		}
		var out workspace.ReadScreenResult
		if err := json.Unmarshal(result.Result, &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.Text, "Ranjan Kumar @200,60") || !strings.Contains(out.Note, "OCR") || len(out.Nodes) != 1 || out.Nodes[0].X == nil {
			t.Fatalf("read %d = %+v; want the recognized line placed in the 1024-wide view, noted as OCR", i, out)
		}
	}
	if reader.count() != 1 {
		t.Fatalf("tree read %d times; want it left alone while it rests", reader.count())
	}
	if len(ocr.sizes) != 2 || ocr.sizes[0] != image.Pt(2048, 1280) {
		t.Fatalf("OCR read %v; want the screen at its own size", ocr.sizes)
	}
}

// slowElements never answers an element action until ctx ends.
type slowElements struct{ pressed int }

func (e *slowElements) Press(ctx context.Context, _ desktop.Node) error {
	e.pressed++
	<-ctx.Done()
	return ctx.Err()
}
func (e *slowElements) Focus(ctx context.Context, n desktop.Node) error { return e.Press(ctx, n) }
func (e *slowElements) Insert(ctx context.Context, n desktop.Node, _ string) error {
	return e.Press(ctx, n)
}

// A click by target whose element doesn't answer uses the pointer within
// the element budget.
func TestClickByTargetUsesThePointerWhenTheElementDoesNotAnswer(t *testing.T) {
	fake := &fakeDesktop{displays: []desktop.Display{{Bounds: image.Rect(0, 0, 2048, 1280), Primary: true}},
		tree: desktop.Tree{Window: "Sign in", Nodes: []desktop.Node{{Role: "push button", Name: "Continue", Bounds: image.Rect(1000, 600, 1100, 640), Ref: "x"}}}}
	elements := &slowElements{}
	s := newScreenControl(func() (Desktop, error) {
		return Desktop{Screen: fake, Input: fake, Reader: fake, Elements: elements}, nil
	}, nil)
	no := false
	started := time.Now()
	result := desktopCall(t, s, workspace.OpClick, workspace.PointerInput{Target: &workspace.Target{Text: "Continue"}, Screenshot: &no})
	if !result.OK {
		t.Fatalf("click: %+v", result.Error)
	}
	if took := time.Since(started); took > elementBudget+time.Second {
		t.Fatalf("click took %s", took)
	}
	if elements.pressed != 1 || !strings.Contains(strings.Join(fake.events, "\n"), "button 0 true 1") {
		t.Fatalf("pressed %d, events %v; want one try through accessibility, then the pointer", elements.pressed, fake.events)
	}
	// Resting, the next click goes straight to the pointer.
	fake.events = nil
	if result := desktopCall(t, s, workspace.OpClick, workspace.PointerInput{Target: &workspace.Target{Text: "Continue"}, Screenshot: &no}); !result.OK {
		t.Fatalf("second click: %+v", result.Error)
	}
	if elements.pressed != 1 {
		t.Fatalf("pressed %d; want accessibility skipped while it rests", elements.pressed)
	}
}
