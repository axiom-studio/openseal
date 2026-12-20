package llm

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/trace"
)

// Client runs model steps against a provider endpoint the caller names:
// a model step request in, the provider's wire format out, the streamed
// reply back as the step's result. The caller supplies where and with
// what credential each step is sent (Binding); everything between is this
// package's, so every host renders a step the same way.
type Client struct {
	// HTTP sends the calls. Nil uses a client of the package's own; give
	// one client to every step so its connections are kept alive.
	HTTP *http.Client
	// Binding is the endpoint, credential and model settings of a step.
	// It is asked before every step, so a caller can renew a short-lived
	// credential between steps.
	Binding func(ctx context.Context, request models.ModelStepRequest) (Binding, error)
	// Provider picks the adapter for a step's binding.
	Provider func(Binding) StepProvider
	// GzipRequests sends request bodies gzip-encoded (Content-Encoding:
	// gzip). Only for an endpoint that decodes them: the model gateway
	// does since axiomcloud v1.1.61, providers' own APIs mostly don't.
	// Across a long link it pays: Cloudflare in front of the gateway
	// waits about one more round trip for a body over 64 KiB, and a
	// step's request (a screenshot and the run's history) is 90–170 KB
	// raw but under 64 KiB gzipped.
	GzipRequests bool
}

var defaultHTTP = &http.Client{Transport: http.DefaultTransport}

// Step runs one model step: it validates the request, takes the step's
// binding and its adapter and runs the provider calls with RunStep.
// preview, when not nil, takes what the step streams.
func (c *Client) Step(ctx context.Context, request models.ModelStepRequest, preview Preview) (*models.ModelStepResult, error) {
	started := time.Now()
	if c == nil || c.Binding == nil {
		return nil, errors.New("model step client has no binding")
	}
	if c.Provider == nil {
		return nil, errors.New("model step client has no provider")
	}
	if err := request.Validate(); err != nil {
		return nil, modelstep.NewTurnHostFailure(FailureInvalidRequest, err.Error(), false)
	}
	ctx = WithStepTrace(ctx, request.RunID, request.StepID)
	binding, err := c.Binding(ctx, request)
	if err != nil {
		return nil, err
	}
	base := c.HTTP
	if base == nil {
		base = defaultHTTP
	}
	return RunStep(ctx, c.Provider(binding), gatewayHeaderClient(base, c.GzipRequests), binding, request, preview, started)
}

// gatewayHeaderClient is base with a transport that reports the output
// limit the model gateway applied to a call (RecordGatewayOutputCap) and
// sends the step's trace id (trace.Transport), gzipping request bodies
// when gzipped is set: outside the trace, so its http.send counts the
// bytes sent.
func gatewayHeaderClient(base *http.Client, gzipped bool) *http.Client {
	client := *base
	transport := base.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	client.Transport = trace.Transport{Base: gatewayHeaderTransport{base: transport}}
	if gzipped {
		client.Transport = gzipTransport{base: client.Transport}
	}
	return &client
}

// gzipTransport sends each request's body gzip-encoded.
type gzipTransport struct{ base http.RoundTripper }

func (t gzipTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Body == nil || request.Body == http.NoBody || request.Header.Get("Content-Encoding") != "" {
		return t.base.RoundTrip(request)
	}
	body, err := io.ReadAll(request.Body)
	_ = request.Body.Close()
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	// The default level: on step bodies it takes ~1.5 ms per 100 KB and
	// leaves 61% of the bytes, BestSpeed 0.6 ms and 70%.
	writer := gzip.NewWriter(&out)
	if _, err := writer.Write(body); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	compressed := out.Bytes()
	request = request.Clone(request.Context())
	request.Header.Set("Content-Encoding", "gzip")
	request.ContentLength = int64(len(compressed))
	request.Body = io.NopCloser(bytes.NewReader(compressed))
	// HTTP/2 sends the body again on a connection that went away first.
	request.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(compressed)), nil }
	return t.base.RoundTrip(request)
}

type gatewayHeaderTransport struct{ base http.RoundTripper }

func (t gatewayHeaderTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(request)
	if err == nil && response != nil {
		RecordGatewayOutputCap(request.Context(), response.Header)
	}
	return response, err
}
