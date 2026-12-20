package client

import (
	"context"
	"io"

	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// Executor runs calls the way Serve does: present through its Uploader,
// desktop operations on the screen control it opens on first use, and every
// other machine operation with Execute. A host that runs calls outside
// Serve, such as a run's steps on the computer itself, uses the same
// Executor as Serve so both share one screen.
type Executor struct {
	uploader Uploader
	screen   *screenControl
}

// ExecutorOptions are an Executor's screen and the person's confirm; see
// ServeOptions for each.
type ExecutorOptions struct {
	Desktop func() (Desktop, error)
	Confirm Confirmer
	Log     io.Writer
}

// NewExecutor builds an Executor. uploader sends a present call's files;
// nil refuses present calls.
func NewExecutor(uploader Uploader, options ExecutorOptions) *Executor {
	screen := newScreenControl(options.Desktop, options.Confirm)
	screen.log = options.Log
	if screen.log == nil {
		screen.log = io.Discard
	}
	return &Executor{uploader: uploader, screen: screen}
}

// Execute runs one call.
func (e *Executor) Execute(ctx context.Context, call bridge.Call) bridge.Result {
	switch {
	case call.Op == bridge.OpPresent:
		if e.uploader == nil {
			return bridge.Result{ID: call.ID, Error: &bridge.CallError{Code: bridge.ErrorFailed, Message: "Files can't be sent from here."}}
		}
		return Present(ctx, call, e.uploader)
	case workspace.DesktopOp(call.Op):
		return e.screen.execute(ctx, call)
	}
	return Execute(ctx, call)
}

// Capture takes a full screenshot of the main display for the host
// itself, such as the screen a run starts on or a warm-up of the capture;
// run is the run it is shown to ("" for none). The screenshot op only
// zooms, so a host takes the whole screen here.
func (e *Executor) Capture(ctx context.Context, run string) (workspace.ScreenshotResult, error) {
	return e.screen.capture(ctx, run, workspace.ScreenshotInput{})
}

// Windows lists the windows on the screen, the focused one marked; an
// error wrapping desktop.ErrUnsupported where this computer can't.
func (e *Executor) Windows(ctx context.Context) ([]desktop.Window, error) {
	return e.screen.windows(ctx)
}

// FocusWindow gives a window Windows listed the keyboard focus; an error
// wrapping desktop.ErrUnsupported where this computer can't.
func (e *Executor) FocusWindow(ctx context.Context, window desktop.Window) error {
	return e.screen.focusWindow(ctx, window)
}

// GiveBack puts the person's pointer back where they had it before run's
// actions moved it, as run's steps end. Until then it stays where the
// run last acted, so its keys go there; a pointer the person moved since
// is theirs and stays.
func (e *Executor) GiveBack(ctx context.Context, run string) error {
	e.screen.mu.Lock()
	defer e.screen.mu.Unlock()
	return e.screen.giveBack(ctx, run)
}

// Close releases the screen control.
func (e *Executor) Close() { e.screen.close() }
