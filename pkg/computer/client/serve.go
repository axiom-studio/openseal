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
	"strings"
	"sync"
	"time"

	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/computer/wake"
	"github.com/axiom-studio/openseal/pkg/runtime/steptiming"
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
	// CloseIdleConnections drops the connections kept for reuse; after a
	// sleep they are dead.
	CloseIdleConnections()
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
	// Wake says when the computer woke from sleep: Serve then drops its
	// requests and connections to the host and polls again at once. Nil
	// waits for them to time out.
	Wake *wake.Watcher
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
		executor := NewExecutor(host, ExecutorOptions{Desktop: options.Desktop, Confirm: options.Confirm, Log: log})
		defer executor.Close()
		execute = executor.Execute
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

	link := newLink(host)
	woke, unsubscribe := options.Wake.Subscribe()
	defer unsubscribe()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-woke:
				fmt.Fprintf(log, "This computer woke from sleep. Reconnecting to %s...\n", name)
				link.wake()
			}
		}
	}()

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
			if err := waitForSlot(ctx, host, link, name, slots, heartbeat, log); err != nil {
				return err
			}
		}
		pollCtx, reset, stopPoll := link.request(ctx)
		call, err := host.Next(pollCtx, bridge.LongPollSeconds)
		stopPoll()
		if err != nil {
			<-slots
			if errors.Is(err, ErrDisconnected) {
				return err
			}
			if ctx.Err() != nil {
				return serveEnd(ctx)
			}
			if closed(reset) {
				// The computer woke: poll again now, on a new connection,
				// and say so once it answers.
				backoff, online = first, false
				continue
			}
			if online {
				fmt.Fprintf(log, "Lost the connection to %s (%v). Retrying...\n", name, err)
				online = false
			}
			select {
			case <-time.After(backoff):
				backoff = min(backoff*2, maxBackoff)
			case <-reset:
				// The computer woke: the network it comes back to is new.
				backoff = first
			case <-ctx.Done():
				return serveEnd(ctx)
			}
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
			timings := steptiming.New()
			result := execute(steptiming.With(ctx, timings), call)
			ran := time.Since(started)
			posting := time.Now()
			postCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), resultTimeout)
			defer stop()
			if err := postResult(postCtx, host, link, result); err != nil {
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
			fmt.Fprintf(log, "%s: %s in %s, result %d KB sent in %s%s\n", call.Op, outcome, ran.Round(time.Millisecond),
				len(result.Result)>>10, time.Since(posting).Round(time.Millisecond), phases(timings))
		}(*call)
	}
}

// waitForSlot waits until a call slot frees, sending a heartbeat every
// interval meanwhile: the host only hears from a computer when it polls,
// and long commands in every slot must not make it look offline. It returns
// nil with a slot taken, or Serve's result when Serve must end.
func waitForSlot(ctx context.Context, host Transport, link *link, name string, slots chan struct{}, interval time.Duration, log io.Writer) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case slots <- struct{}{}:
			return nil
		case <-ctx.Done():
			return serveEnd(ctx)
		case <-link.reset():
			// The computer woke: tell the host it is back now, not at the
			// next tick.
			if err := heartbeatNow(ctx, host, link, name, log); err != nil {
				return err
			}
		case <-ticker.C:
			if err := heartbeatNow(ctx, host, link, name, log); err != nil {
				return err
			}
		}
	}
}

// heartbeatNow sends one heartbeat on the current connection. It returns
// an error only when Serve must end.
func heartbeatNow(ctx context.Context, host Transport, link *link, name string, log io.Writer) error {
	requestCtx, reset, stop := link.request(ctx)
	err := host.Heartbeat(requestCtx)
	stop()
	switch {
	case errors.Is(err, ErrDisconnected):
		return err
	case err != nil && ctx.Err() == nil && !closed(reset):
		// The next heartbeat or poll tries again.
		fmt.Fprintf(log, "Could not reach %s (%v). Retrying...\n", name, err)
	}
	return nil
}

// postResult sends a result on the current connection, and again on a new
// one when the computer woke while it was being sent, until ctx ends.
func postResult(ctx context.Context, host Transport, link *link, result bridge.Result) error {
	for {
		requestCtx, reset, stop := link.request(ctx)
		err := host.PostResult(requestCtx, result)
		stop()
		if err == nil || ctx.Err() != nil || !closed(reset) {
			return err
		}
	}
}

// link is the bridge's current connection to the host. A wake from sleep
// resets it: every request on it ends at once, rather than waiting out its
// timeout on a connection that died while the computer slept, and the
// next request opens a new one.
type link struct {
	host Transport

	mu sync.Mutex
	// woke is closed when the connection is reset, then replaced.
	woke chan struct{}
}

func newLink(host Transport) *link {
	return &link{host: host, woke: make(chan struct{})}
}

// reset is closed when the current connection is reset.
func (l *link) reset() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.woke
}

// request is the context of one request on the current connection: it
// ends with ctx or when the connection is reset, which closes reset. stop
// lets it go.
func (l *link) request(ctx context.Context) (requestCtx context.Context, reset <-chan struct{}, stop func()) {
	reset = l.reset()
	requestCtx, cancel := context.WithCancel(ctx)
	go func() {
		select {
		case <-reset:
			cancel()
		case <-requestCtx.Done():
		}
	}()
	return requestCtx, reset, cancel
}

// wake ends every request on the current connection, drops the idle ones
// and starts a new connection.
func (l *link) wake() {
	l.mu.Lock()
	close(l.woke)
	l.woke = make(chan struct{})
	l.mu.Unlock()
	l.host.CloseIdleConnections()
}

func closed(reset <-chan struct{}) bool {
	select {
	case <-reset:
		return true
	default:
		return false
	}
}

func serveEnd(ctx context.Context) error {
	if cause := context.Cause(ctx); errors.Is(cause, ErrDisconnected) {
		return cause
	}
	return nil
}

// phases is where a call's time went (settle, focus, capture …), as
// "; name_ms=… name_n=…" for its log line, or "" when nothing was timed.
func phases(timings *steptiming.Timings) string {
	fields := timings.Fields()
	if len(fields) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(";")
	for i := 0; i+1 < len(fields); i += 2 {
		fmt.Fprintf(&b, " %v=%v", fields[i], fields[i+1])
	}
	return b.String()
}
