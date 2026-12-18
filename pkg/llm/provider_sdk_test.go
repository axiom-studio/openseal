package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"syscall"
	"testing"

	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

func TestResponsesStreamFailureSeparatesRejectionsFromFailedResponses(t *testing.T) {
	for _, test := range []struct {
		code      string
		wantCode  string
		retryable bool
	}{
		{"modality_contract_violation", "provider_request_rejected", false},
		{"invalid_prompt", "provider_request_rejected", false},
		{"image_too_large", "provider_request_rejected", false},
		{"server_error", "provider_response_failed", true},
		{"rate_limit_exceeded", "provider_response_failed", true},
		{"provider_response_failed", "provider_response_failed", true},
		{"", "provider_response_failed", true},
	} {
		var failure *modelstep.TurnHostFailure
		if err := hostedResponsesStreamFailure(test.code); !errors.As(err, &failure) || failure.Code != test.wantCode || failure.Retryable != test.retryable {
			t.Fatalf("code=%s failure=%+v", test.code, failure)
		}
	}
}

func TestHostedProviderDiagnosticsDoNotRetainRawErrorText(t *testing.T) {
	for _, test := range []struct {
		value string
		want  string
	}{
		{"unsupported_parameter", "unsupported_parameter"},
		{"token sk-private-secret", ""},
		{"bearer/token", ""},
		{"", ""},
	} {
		if got := hostedDiagnosticIdentifier(test.value); got != test.want {
			t.Fatalf("identifier %q = %q, want %q", test.value, got, test.want)
		}
	}
	if got := hostedDiagnosticParameter("tools[0].function.parameters"); got != "tools[0].function.parameters" {
		t.Fatalf("safe parameter = %q", got)
	}
	if got := hostedDiagnosticParameter("tools[0] bearer sk-private-secret"); got != "" {
		t.Fatalf("unsafe parameter retained: %q", got)
	}
	if got := hostedDiagnosticHint("Unsupported parameter: 'max_tokens'. Secret sk-private-secret"); got != "max_tokens" {
		t.Fatalf("diagnostic hint = %q", got)
	}
	if got := hostedDiagnosticHint("Secret sk-private-secret"); got != "" {
		t.Fatalf("raw message leaked into hint: %q", got)
	}
}

func TestNativeToolRejectionRequiresExplicitUnsupportedSignal(t *testing.T) {
	for _, test := range []struct {
		name, param, message, code string
		status                     int
		want                       bool
	}{
		{"unsupported parameter", "tools", "This model does not support tools", "unsupported_parameter", 400, true},
		{"unsupported phrase", "", "Tool calling is not available for this model", "", 422, true},
		{"invalid arguments", "tools", "Function arguments are invalid", "invalid_request", 400, false},
		{"provider failure", "tools", "Tools are not supported", "unsupported_parameter", 500, false},
		{"unrelated rejection", "", "This model does not support images", "unsupported_parameter", 400, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := hostedProviderRejectsNativeTools(test.status, test.param, test.message, test.code); got != test.want {
				t.Fatalf("native tool rejection = %t, want %t", got, test.want)
			}
		})
	}
}

func TestHostedTransportKindNamesTheFailureWithoutItsText(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("read body: %w", io.ErrUnexpectedEOF), "eof"},
		{fmt.Errorf("read: %w", syscall.ECONNRESET), "reset"},
		{fmt.Errorf("read: %w", syscall.EPIPE), "reset"},
		{context.DeadlineExceeded, "timeout"},
		{fmt.Errorf("decode event: %w", &json.SyntaxError{Offset: 3}), "decode"},
		{errors.New("something else"), "other"},
	} {
		if got := hostedTransportKind(tc.err); got != tc.want {
			t.Errorf("%v: got %s, want %s", tc.err, got, tc.want)
		}
	}
}
