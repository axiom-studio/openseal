// Package client is the bridge that runs on a person's computer: it
// long-polls a host for calls and answers them (Serve), running commands and
// reading, writing and listing files only inside the folders the person
// allowed, and seeing and using the screen when the binary hands it a
// Desktop. How it reaches the host is a Transport; how it is kept running is
// a ServiceManager.
//
// pair.go, api.go and config.go are one host's pairing, Transport and
// config folder; they leave this package once that host has its own.
//
// It imports no platform backend and no cgo, so it builds with
// CGO_ENABLED=0 for every platform; the binary picks the screen backend
// (pkg/computer/desktop/...).
package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// Concurrency is how many calls run at once.
const Concurrency = 4

// resultTimeout bounds sending one result, retries included.
const resultTimeout = time.Minute

// maxBackoff bounds the wait between polls after a network error.
const maxBackoff = 30 * time.Second

// ErrDisconnected means the host no longer knows this computer: it was
// disconnected there, or its key no longer matches. A Transport returns an
// error that is ErrDisconnected (errors.Is), worded for its host; Serve
// returns that error.
var ErrDisconnected = errors.New("this computer was disconnected from the host")

// Transport is how the bridge reaches its host.
type Transport interface {
	// Next waits up to wait seconds for a call. It returns nil when none
	// came.
	Next(ctx context.Context, wait int) (*bridge.Call, error)
	// Heartbeat tells the host this computer is still there without
	// claiming a call, for while every call slot is busy.
	Heartbeat(ctx context.Context) error
	// PostResult answers a call.
	PostResult(ctx context.Context, result bridge.Result) error
	// Uploader sends the files of a present call.
	Uploader
	// ServerOffset is how far the host's clock is ahead of this computer's.
	ServerOffset() time.Duration
}

// ServeOptions tune Serve; the zero value is the real bridge.
type ServeOptions struct {
	// Host names the host in log lines; "the host" when empty.
	Host string
	// Log receives one line per call and per connection problem. Commands,
	// paths and contents are never logged.
	Log io.Writer
	// Execute runs a call; when nil, Present for a present call (sending
	// its files through the Transport), the Desktop for a desktop
	// operation, and the package Execute for every other.
	Execute func(context.Context, bridge.Call) bridge.Result
	// Desktop opens this computer's screen control on the first desktop
	// operation, and again after it fails; nil when this binary has none,
	// so those operations fail as not supported.
	Desktop func() (Desktop, error)
	// Confirm gives the person a moment to cancel a click or key the model
	// marked consequential, and owns how long that moment is. Nil (the
	// headless bridge, with no window to show it in) runs those steps like
	// any other; either way the computer's approval setting still applies
	// on the host.
	Confirm Confirmer
	// Backoff is the first wait after a failed poll; 1s when zero.
	Backoff time.Duration
	// Heartbeat is how often to tell the host this computer is still there
	// while every slot is busy; bridge.HeartbeatSeconds when zero.
	Heartbeat time.Duration
}

// Serve long-polls for calls and answers them, up to Concurrency at a time,
// until ctx ends (nil) or the host no longer knows this computer (an error
// that is ErrDisconnected).
func Serve(ctx context.Context, host Transport, options ServeOptions) error {
	log := options.Log
	if log == nil {
		log = io.Discard
	}
	execute := options.Execute
	if execute == nil {
		screen := newScreenControl(options.Desktop, options.Confirm)
		screen.log = log
		defer screen.close()
		execute = func(ctx context.Context, call bridge.Call) bridge.Result {
			switch {
			case call.Op == bridge.OpPresent:
				return Present(ctx, call, host)
			case workspace.DesktopOp(call.Op):
				return screen.execute(ctx, call)
			}
			return Execute(ctx, call)
		}
	}
	name := options.Host
	if name == "" {
		name = "the host"
	}
	first := options.Backoff
	if first <= 0 {
		first = time.Second
	}
	heartbeat := options.Heartbeat
	if heartbeat <= 0 {
		heartbeat = bridge.HeartbeatSeconds * time.Second
	}
	// On the way out, stop running calls (cancel runs first) and wait for
	// them to send their results.
	var running sync.WaitGroup
	defer running.Wait()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	slots := make(chan struct{}, Concurrency)
	backoff := first
	online := false
	for {
		// Take a slot before polling, so a fifth call waits on the host
		// rather than being claimed and left idle here.
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return serveEnd(ctx)
		default:
			if err := waitForSlot(ctx, host, name, slots, heartbeat, log); err != nil {
				return err
			}
		}
		call, err := host.Next(ctx, bridge.LongPollSeconds)
		if err != nil {
			<-slots
			if errors.Is(err, ErrDisconnected) {
				return err
			}
			if ctx.Err() != nil {
				return serveEnd(ctx)
			}
			if online {
				fmt.Fprintf(log, "Lost the connection to %s (%v). Retrying...\n", name, err)
				online = false
			}
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				return serveEnd(ctx)
			}
			backoff = min(backoff*2, maxBackoff)
			continue
		}
		if !online {
			fmt.Fprintln(log, "Connected. Waiting for calls.")
			online = true
		}
		backoff = first
		if call == nil {
			<-slots
			continue
		}
		// The deadline is on the host's clock; run against this one's.
		if call.DeadlineUnixMs > 0 {
			call.DeadlineUnixMs -= host.ServerOffset().Milliseconds()
		}
		running.Add(1)
		go func(call bridge.Call) {
			defer running.Done()
			defer func() { <-slots }()
			started := time.Now()
			result := execute(ctx, call)
			ran := time.Since(started)
			posting := time.Now()
			postCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), resultTimeout)
			defer stop()
			if err := host.PostResult(postCtx, result); err != nil {
				if errors.Is(err, ErrDisconnected) {
					cancel(err)
					return
				}
				fmt.Fprintf(log, "%s: could not send the result: %v\n", call.Op, err)
				return
			}
			outcome := "done"
			if !result.OK && result.Error != nil {
				outcome = result.Error.Code
			}
			// Running and sending are timed apart: a screenshot's time is
			// mostly sending its picture to a far-away host.
			fmt.Fprintf(log, "%s: %s in %s, result %d KB sent in %s\n", call.Op, outcome, ran.Round(time.Millisecond),
				len(result.Result)>>10, time.Since(posting).Round(time.Millisecond))
		}(*call)
	}
}

// waitForSlot waits until a call slot frees, sending a heartbeat every
// interval meanwhile: the host only hears from a computer when it polls,
// and long commands in every slot must not make it look offline. It returns
// nil with a slot taken, or Serve's result when Serve must end.
func waitForSlot(ctx context.Context, host Transport, name string, slots chan struct{}, interval time.Duration, log io.Writer) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case slots <- struct{}{}:
			return nil
		case <-ctx.Done():
			return serveEnd(ctx)
		case <-ticker.C:
			err := host.Heartbeat(ctx)
			switch {
			case errors.Is(err, ErrDisconnected):
				return err
			case err != nil && ctx.Err() == nil:
				// The next heartbeat or poll tries again.
				fmt.Fprintf(log, "Could not reach %s (%v). Retrying...\n", name, err)
			}
		}
	}
}

func serveEnd(ctx context.Context) error {
	if cause := context.Cause(ctx); errors.Is(cause, ErrDisconnected) {
		return cause
	}
	return nil
}
