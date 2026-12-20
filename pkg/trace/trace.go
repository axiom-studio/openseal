// Package trace follows one command across the desktop app, HelloSeal's
// servers and the model gateway, so every millisecond of it can be read
// from logs. A command is named by its trace id: the Run's id, and the step's
// for a model step ("run/step"). Every request between the app, sentinel,
// atlas and the gateway carries it in the Header, and every timing is one
// log line, a Span, that names it.
//
// Spans cost a log line each: no database write, no network call. Code
// records spans on its context; nothing is written until the process puts a
// Sink there (the app's log file, a server's logger), so a library records
// unconditionally.
package trace

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"time"
)

// Header carries a request's trace id ("run" or "run/step").
const Header = "X-HelloSeal-Trace"

// ID names the command a span or request belongs to: its Run, and the step
// for a model step.
type ID struct {
	Run  string
	Step string
}

// String is the id as Header carries it.
func (id ID) String() string {
	if id.Step == "" {
		return id.Run
	}
	return id.Run + "/" + id.Step
}

// ParseID reads a Header value; an empty or malformed value is the zero ID.
func ParseID(value string) ID {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 256 {
		return ID{}
	}
	run, step, _ := strings.Cut(value, "/")
	return ID{Run: run, Step: step}
}

// Span is one timed piece of a command: what ran (Name), when it started on
// the clock of the process that wrote it, and for how long. A moment (speech
// ended, an offer arrived) is a span of zero duration.
type Span struct {
	Name     string
	Start    time.Time
	Duration time.Duration
	Run      string
	Step     string
	Attrs    map[string]any
}

type spanJSON struct {
	Name       string         `json:"name"`
	Start      string         `json:"start"`
	DurationMS float64        `json:"duration_ms"`
	Run        string         `json:"run,omitempty"`
	Step       string         `json:"step,omitempty"`
	Attrs      map[string]any `json:"attrs,omitempty"`
}

func (s Span) wire() spanJSON {
	return spanJSON{Name: s.Name, Start: s.Start.UTC().Format(time.RFC3339Nano),
		DurationMS: float64(s.Duration.Microseconds()) / 1000, Run: s.Run, Step: s.Step, Attrs: s.Attrs}
}

// Prefix starts every span line, so a reader finds spans among other lines.
const Prefix = "trace span "

// Line is the span as one log line: Prefix and the span as JSON.
func (s Span) Line() string {
	raw, err := json.Marshal(s.wire())
	if err != nil {
		// An attribute that can't be encoded drops the attributes, not the span.
		w := s.wire()
		w.Attrs = map[string]any{"attrs_error": err.Error()}
		raw, _ = json.Marshal(w)
	}
	return Prefix + string(raw)
}

// Fields are the span as structured log fields, for a logger whose message
// is "trace span" (sentinel's zap, slog).
func (s Span) Fields() []any {
	w := s.wire()
	fields := []any{"name", w.Name, "start", w.Start, "duration_ms", w.DurationMS}
	if w.Run != "" {
		fields = append(fields, "trace_run", w.Run)
	}
	if w.Step != "" {
		fields = append(fields, "trace_step", w.Step)
	}
	if len(w.Attrs) > 0 {
		fields = append(fields, "attrs", w.Attrs)
	}
	return fields
}

// Sink writes the spans a process records. It is called on the recording
// goroutine and must not block on the network.
type Sink func(Span)

// WriterSink writes each span as a Line to w, one write per line.
func WriterSink(w io.Writer) Sink {
	if w == nil {
		return nil
	}
	var mu sync.Mutex
	return func(s Span) {
		line := s.Line() + "\n"
		mu.Lock()
		_, _ = io.WriteString(w, line)
		mu.Unlock()
	}
}

type sinkKey struct{}
type idKey struct{}

// LogSink writes each span as a "trace span" message with the span's
// Fields, for a structured logger such as zap's Infow or slog.Info.
func LogSink(log func(msg string, keysAndValues ...any)) Sink {
	if log == nil {
		return nil
	}
	return func(s Span) { log("trace span", s.Fields()...) }
}

// WithSink returns ctx whose spans go to sink.
func WithSink(ctx context.Context, sink Sink) context.Context {
	if sink == nil {
		return ctx
	}
	return context.WithValue(ctx, sinkKey{}, sink)
}

// SinkOf is the sink ctx carries, nil when none.
func SinkOf(ctx context.Context) Sink {
	if ctx == nil {
		return nil
	}
	sink, _ := ctx.Value(sinkKey{}).(Sink)
	return sink
}

// WithID returns ctx naming id; spans recorded on it and requests sent with
// it carry id. A zero id leaves ctx as it is.
func WithID(ctx context.Context, id ID) context.Context {
	if id.Run == "" {
		return ctx
	}
	return context.WithValue(ctx, idKey{}, id)
}

// IDOf is the id ctx names, the zero ID when none.
func IDOf(ctx context.Context) ID {
	if ctx == nil {
		return ID{}
	}
	id, _ := ctx.Value(idKey{}).(ID)
	return id
}

// Emit writes s to ctx's sink, with ctx's id when s names no run.
func Emit(ctx context.Context, s Span) {
	sink := SinkOf(ctx)
	if sink == nil {
		return
	}
	if s.Run == "" {
		id := IDOf(ctx)
		s.Run = id.Run
		if s.Step == "" {
			s.Step = id.Step
		}
	}
	sink(s)
}

// Since records span name from start to now. attrs are key, value pairs.
//
//	defer trace.Since(ctx, "journal.write", time.Now())
func Since(ctx context.Context, name string, start time.Time, attrs ...any) {
	if SinkOf(ctx) == nil {
		return
	}
	Emit(ctx, Span{Name: name, Start: start, Duration: time.Since(start), Attrs: attrsOf(attrs)})
}

// Mark records the moment name happened (a span of zero duration).
func Mark(ctx context.Context, name string, attrs ...any) {
	if SinkOf(ctx) == nil {
		return
	}
	Emit(ctx, Span{Name: name, Start: time.Now(), Attrs: attrsOf(attrs)})
}

// Phases records each step timing phase (steptiming.Timings.Observe) as a
// span of ctx's id named after the phase.
func Phases(ctx context.Context) func(phase string, start time.Time, d time.Duration) {
	if SinkOf(ctx) == nil {
		return nil
	}
	return func(phase string, start time.Time, d time.Duration) {
		Emit(ctx, Span{Name: phase, Start: start, Duration: d})
	}
}

func attrsOf(kv []any) map[string]any {
	if len(kv) < 2 {
		return nil
	}
	attrs := make(map[string]any, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		key, ok := kv[i].(string)
		if !ok {
			continue
		}
		if d, ok := kv[i+1].(time.Duration); ok {
			attrs[key] = float64(d.Microseconds()) / 1000
			continue
		}
		attrs[key] = kv[i+1]
	}
	return attrs
}
