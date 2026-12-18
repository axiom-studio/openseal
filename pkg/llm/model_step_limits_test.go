package llm

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

func limitsTestFailure(t *testing.T, err error) *modelstep.TurnHostFailure {
	t.Helper()
	var failure *modelstep.TurnHostFailure
	if !errors.As(err, &failure) {
		t.Fatalf("err = %v, want a TurnHostFailure", err)
	}
	return failure
}

// Chat and Responses leave the cap to the provider when nothing bounds it;
// a summary call is capped at its ceiling.
func TestStepOutputCapLeavesAnUnboundedCallToTheProvider(t *testing.T) {
	chat := Binding{Provider: "deepseek_api", Model: "deepseek-chat"}
	request := models.ModelStepRequest{Purpose: models.ModelStepPurposeStep}
	if limit, source := stepOutputCap(request, chat, 100); limit != 0 || source != hostedOutputLimitNone {
		t.Fatalf("unbounded chat cap = %d %s", limit, source)
	}
	request.Purpose = models.ModelStepPurposeSummary
	if limit, source := stepOutputCap(request, chat, 100); limit != stepSummaryOutputCeiling || source != hostedOutputLimitSummary {
		t.Fatalf("summary cap = %d %s", limit, source)
	}
}

// A truncation names the limit that applied: a provider that stopped well
// below the cap applied its own, a Vault binding points at its setting and
// a call without any cap names the provider's maximum.
func TestOutputTruncatedFailureNamesTheLimitThatApplied(t *testing.T) {
	failure := limitsTestFailure(t, hostedProviderOutputTruncatedFailure(hostedOutputLimit{tokens: 384000, source: hostedOutputLimitProvider, gateway: true}, 32768))
	if !strings.Contains(failure.Message, "at 32768 tokens, below the 384000") || failure.OutputTokens != 32768 || failure.OutputLimitTokens != 384000 {
		t.Fatalf("provider stop = %#v", failure)
	}
	failure = limitsTestFailure(t, hostedProviderOutputTruncatedFailure(hostedOutputLimit{tokens: 4096, source: hostedOutputLimitProvider}, 0))
	if !strings.Contains(failure.Message, "at 4096 tokens") || !strings.Contains(failure.Message, "Vault provider maximum") {
		t.Fatalf("vault truncation = %#v", failure)
	}
	failure = limitsTestFailure(t, hostedProviderOutputTruncatedFailure(hostedOutputLimit{source: hostedOutputLimitNone, gateway: true}, 0))
	if !strings.Contains(failure.Message, "provider's own output maximum") {
		t.Fatalf("uncapped truncation = %#v", failure)
	}
}

func TestRetryAfterReadsProviderHints(t *testing.T) {
	for _, test := range []struct {
		header http.Header
		want   time.Duration
	}{
		{http.Header{"Retry-After": []string{"2"}}, 2 * time.Second},
		{http.Header{"Retry-After-Ms": []string{"1500"}, "Retry-After": []string{"9"}}, 1500 * time.Millisecond},
		{http.Header{"Retry-After": []string{"soon"}}, 0},
		{http.Header{}, 0},
	} {
		if got := hostedRetryAfter(&http.Response{Header: test.header}); got != test.want {
			t.Errorf("%v: got %s, want %s", test.header, got, test.want)
		}
	}
}
