package trace_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/runtime/steptiming"
	"github.com/axiom-studio/openseal/pkg/trace"
)

type spans struct {
	mu  sync.Mutex
	got []trace.Span
}

func (s *spans) sink(span trace.Span) {
	s.mu.Lock()
	s.got = append(s.got, span)
	s.mu.Unlock()
}

func (s *spans) named(name string) []trace.Span {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []trace.Span
	for _, span := range s.got {
		if span.Name == name {
			out = append(out, span)
		}
	}
	return out
}

func TestASpanIsOneLineNamingItsRunAndStep(t *testing.T) {
	var out strings.Builder
	ctx := trace.WithSink(context.Background(), trace.WriterSink(&out))
	ctx = trace.WithID(ctx, trace.ParseID("run-1/step-2"))
	start := time.Date(2026, 12, 20, 10, 0, 0, 123456000, time.UTC)
	trace.Emit(ctx, trace.Span{Name: "journal.write", Start: start, Duration: 1500 * time.Microsecond, Attrs: map[string]any{"bytes": 42}})

	line := out.String()
	if !strings.HasPrefix(line, trace.Prefix) || strings.Count(line, "\n") != 1 {
		t.Fatalf("line = %q", line)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(strings.TrimSpace(line), trace.Prefix)), &got); err != nil {
		t.Fatal(err)
	}
	if got["name"] != "journal.write" || got["run"] != "run-1" || got["step"] != "step-2" ||
		got["start"] != "2026-12-20T10:00:00.123456Z" || got["duration_ms"] != 1.5 {
		t.Fatalf("span = %v", got)
	}
	if attrs, _ := got["attrs"].(map[string]any); attrs["bytes"] != float64(42) {
		t.Fatalf("attrs = %v", got["attrs"])
	}
}

func TestNothingIsRecordedWithoutASink(t *testing.T) {
	// No sink: no panic, nothing to do.
	trace.Since(context.Background(), "x", time.Now())
	trace.Mark(context.Background(), "x")
	if trace.Phases(context.Background()) != nil {
		t.Fatal("phases without a sink")
	}
}

func TestEachStepPhaseIsASpanOfTheStep(t *testing.T) {
	var got spans
	ctx := trace.WithID(trace.WithSink(context.Background(), got.sink), trace.ID{Run: "r", Step: "s"})
	timings := steptiming.New()
	timings.Observe(trace.Phases(ctx))
	timings.Add("settle", 30*time.Millisecond)
	timings.Add("settle", 10*time.Millisecond)

	settles := got.named("settle")
	if len(settles) != 2 || settles[0].Run != "r" || settles[0].Step != "s" || settles[0].Duration != 30*time.Millisecond {
		t.Fatalf("spans = %+v", got.got)
	}
	if timings.Duration("settle") != 40*time.Millisecond {
		t.Fatalf("summed = %s", timings.Duration("settle"))
	}
}

func TestARequestCarriesItsTraceIDAndANewConnectionLogsTheServersClockOffset(t *testing.T) {
	const skew = 2 * time.Second
	var header string
	server := httptest.NewServer(trace.Stamp(nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header = r.Header.Get(trace.Header)
		if trace.IDOf(r.Context()).Step != "step-9" {
			t.Errorf("server context id = %+v", trace.IDOf(r.Context()))
		}
		w.WriteHeader(http.StatusOK)
	})))
	defer server.Close()
	// The server's clock runs skew ahead: rewrite its stamp.
	client := &http.Client{Transport: trace.Transport{Base: skewed{base: http.DefaultTransport, by: skew}}}

	var got spans
	ctx := trace.WithID(trace.WithSink(context.Background(), got.sink), trace.ID{Run: "run-9", Step: "step-9"})
	for i := 0; i < 2; i++ {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/loop/steps", strings.NewReader(`{"a":1}`))
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if header != "run-9/step-9" {
		t.Fatalf("header = %q", header)
	}
	clocks := got.named("clock")
	if len(clocks) != 1 {
		t.Fatalf("clock spans = %d, want one per connection", len(clocks))
	}
	offset := clocks[0].Attrs["offset_ms"].(float64)
	if offset < 1900 || offset > 2100 {
		t.Fatalf("offset = %v ms, want ~2000", offset)
	}
	sends := got.named("http.send")
	if len(sends) != 2 || sends[0].Attrs["bytes"] != int64(7) {
		t.Fatalf("http.send = %+v", sends)
	}
}

func TestOffsetIsTheMiddleOfTheRoundTrip(t *testing.T) {
	t0 := time.Unix(1000, 0)
	// 100 ms each way, 50 ms on the server, server clock +1 s.
	offset, rtt := trace.Offset(t0, t0.Add(1100*time.Millisecond), t0.Add(1150*time.Millisecond), t0.Add(250*time.Millisecond))
	if offset != time.Second || rtt != 200*time.Millisecond {
		t.Fatalf("offset %s rtt %s", offset, rtt)
	}
}

// skewed moves the server's clock stamp by `by`.
type skewed struct {
	base http.RoundTripper
	by   time.Duration
}

func (s skewed) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := s.base.RoundTrip(r)
	if err != nil {
		return resp, err
	}
	if received, sent, ok := trace.ServerClock(resp.Header); ok {
		resp.Header.Set(trace.ClockHeader, itoa(received.Add(s.by).UnixMicro())+","+itoa(sent.Add(s.by).UnixMicro()))
	}
	return resp, err
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
