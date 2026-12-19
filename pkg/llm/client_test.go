package llm

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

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
