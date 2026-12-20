package trace

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"time"
)

// ClockHeader is the server's clock on a response: when the request reached
// the handler and when the response's headers left it, in Unix
// microseconds ("<received>,<sent>"). With the client's own send and
// receive times it gives the offset between the two clocks (Offset), so
// spans written on the app and on the servers line up on one timeline.
const ClockHeader = "X-HelloSeal-Clock"

// Stamp is next with the server's clock on every response (ClockHeader),
// and the request's trace id (Header) and sink on the request's context.
func Stamp(sink Sink, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received := time.Now()
		ctx := WithSink(r.Context(), sink)
		if id := ParseID(r.Header.Get(Header)); id.Run != "" {
			ctx = WithID(ctx, id)
		}
		r = r.WithContext(ctx)
		next.ServeHTTP(&stampWriter{ResponseWriter: w, received: received}, r)
	})
}

type stampWriter struct {
	http.ResponseWriter
	received time.Time
	wrote    bool
}

func (w *stampWriter) WriteHeader(code int) {
	if !w.wrote {
		w.wrote = true
		w.Header().Set(ClockHeader, strconv.FormatInt(w.received.UnixMicro(), 10)+","+strconv.FormatInt(time.Now().UnixMicro(), 10))
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *stampWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

func (w *stampWriter) Flush() {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Hijack lets a websocket upgrade through.
func (w *stampWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := w.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, errors.New("trace: response writer can't be hijacked")
}

func (w *stampWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// ServerClock reads ClockHeader; ok is false without one.
func ServerClock(h http.Header) (received, sent time.Time, ok bool) {
	a, b, found := strings.Cut(h.Get(ClockHeader), ",")
	if !found {
		return time.Time{}, time.Time{}, false
	}
	r, err1 := strconv.ParseInt(strings.TrimSpace(a), 10, 64)
	s, err2 := strconv.ParseInt(strings.TrimSpace(b), 10, 64)
	if err1 != nil || err2 != nil || r <= 0 || s < r {
		return time.Time{}, time.Time{}, false
	}
	return time.UnixMicro(r), time.UnixMicro(s), true
}

// Offset is the server's clock minus the client's, NTP style: the client
// sent at sent and got the reply at got (its clock); the server received at
// received and answered at answered (its clock). rtt is the network round
// trip without the server's time. The error of offset is at most rtt/2.
func Offset(sent, received, answered, got time.Time) (offset, rtt time.Duration) {
	offset = (received.Sub(sent) + answered.Sub(got)) / 2
	rtt = got.Sub(sent) - answered.Sub(received)
	return offset, rtt
}

// Transport sends each request with its context's trace id in Header. On
// a new connection to a server that stamps its clock (Stamp), it records a
// "clock" span with the offset of the server's clock to this one, once per
// connection; its path tells which server behind one host answered (the
// gateway or HelloSeal's bridge). It records when the request's body was written ("http.send",
// with its size), so an upload shows apart from the server's time.
type Transport struct {
	Base http.RoundTripper
}

func (t Transport) RoundTrip(request *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	ctx := request.Context()
	id := IDOf(ctx)
	if id.Run == "" && SinkOf(ctx) == nil {
		return base.RoundTrip(request)
	}
	request = request.Clone(ctx)
	if id.Run != "" && request.Header.Get(Header) == "" {
		request.Header.Set(Header, id.String())
	}
	if SinkOf(ctx) == nil {
		return base.RoundTrip(request)
	}
	started := time.Now()
	var fresh bool
	var headersAt, wroteAt, firstByteAt time.Time
	hooks := &httptrace.ClientTrace{
		GotConn:              func(info httptrace.GotConnInfo) { fresh = !info.Reused },
		WroteHeaders:         func() { headersAt = time.Now() },
		WroteRequest:         func(httptrace.WroteRequestInfo) { wroteAt = time.Now() },
		GotFirstResponseByte: func() { firstByteAt = time.Now() },
	}
	request = request.WithContext(httptrace.WithClientTrace(ctx, hooks))
	response, err := base.RoundTrip(request)
	got := time.Now()
	if !wroteAt.IsZero() {
		Emit(ctx, Span{Name: "http.send", Start: started, Duration: wroteAt.Sub(started),
			Attrs: map[string]any{"host": request.URL.Host, "path": request.URL.Path, "bytes": request.ContentLength}})
	}
	if err != nil || response == nil || !fresh {
		return response, err
	}
	received, answered, ok := ServerClock(response.Header)
	if !ok {
		return response, err
	}
	if !firstByteAt.IsZero() {
		got = firstByteAt
	}
	sent := headersAt
	if sent.IsZero() {
		sent = started
	}
	offset, rtt := Offset(sent, received, answered, got)
	Emit(context.WithoutCancel(ctx), Span{Name: "clock", Start: sent, Duration: got.Sub(sent), Attrs: map[string]any{
		"host": request.URL.Host, "path": request.URL.Path, "offset_ms": float64(offset.Microseconds()) / 1000, "rtt_ms": float64(rtt.Microseconds()) / 1000}})
	return response, err
}
