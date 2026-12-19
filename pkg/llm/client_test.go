package llm

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func TestCredentialBindingRefusesAnIncompleteCredential(t *testing.T) {
	for _, credential := range []Credential{
		{Provider: CredentialOpenAI, Endpoint: "https://gw.example/v1", Model: "gpt"},
		{Provider: CredentialOpenAI, APIKey: "k", Endpoint: "https://gw.example/v1"},
		{Provider: CredentialOpenAI, APIKey: "k", Endpoint: "ftp://gw.example/v1", Model: "gpt"},
		{Provider: CredentialOpenAI, APIKey: "k", Endpoint: "https://user:pw@gw.example/v1", Model: "gpt"},
	} {
		if _, err := credential.Binding(); err == nil {
			t.Errorf("%+v: no error", credential)
		}
	}
}

func TestGatewayGrantExpiryReadsTheClaim(t *testing.T) {
	expires := time.Unix(1900000000, 0)
	token := "agw." + strings.Join([]string{"e30", base64.RawURLEncoding.EncodeToString([]byte(`{"exp":1900000000}`)), "sig"}, ".")
	if got, ok := GatewayGrantExpiry(token); !ok || !got.Equal(expires) {
		t.Fatalf("expiry = %v %v", got, ok)
	}
	if _, ok := GatewayGrantExpiry("sk-plain"); ok {
		t.Fatal("a plain key has no expiry")
	}
}
