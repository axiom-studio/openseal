package connect

import (
	"net/http"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/llm/live/gemini"
	"github.com/axiom-studio/openseal/pkg/llm/live/openai"
)

func TestLive(t *testing.T) {
	client := &http.Client{}
	d, err := Live(LiveModel{Provider: "openai", ID: "gpt-realtime-2.1"}, LiveAuth{APIKey: "k", BaseURL: "https://o.example/v1"})
	if o, ok := d.(*openai.Dialer); err != nil || !ok || o.APIKey != "k" || o.BaseURL != "https://o.example/v1" {
		t.Fatalf("openai = %#v, %v", d, err)
	}
	for _, provider := range []string{"gemini", "Google"} {
		d, err := Live(LiveModel{Provider: provider, ID: "gemini-live-duplex-1"}, LiveAuth{APIKey: "g", HTTP: client})
		if g, ok := d.(*gemini.Dialer); err != nil || !ok || g.APIKey != "g" || g.HTTP != client {
			t.Fatalf("%s = %#v, %v", provider, d, err)
		}
	}
	if _, err := Live(LiveModel{Provider: "anthropic", ID: "x"}, LiveAuth{}); err == nil || !strings.Contains(err.Error(), "anthropic") {
		t.Fatalf("unknown provider err = %v", err)
	}
}
