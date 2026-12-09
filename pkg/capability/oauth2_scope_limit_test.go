package capability

import (
	"fmt"
	"testing"
)

// A server like PostHog lists hundreds of fine-grained scopes; a sign-in that
// asks for all of them is valid up to the limit.
func TestOAuth2RequirementAcceptsManyScopes(t *testing.T) {
	scopes := make([]string, 0, maximumOAuth2Scopes+1)
	for index := 0; index < 240; index++ {
		scopes = append(scopes, fmt.Sprintf("resource_%d:read", index))
	}
	if _, err := NormalizeOAuth2Requirement(&OAuth2Requirement{Provider: "mcp", Subject: OAuth2SubjectUser, Scopes: scopes}); err != nil {
		t.Fatalf("240 scopes: %v", err)
	}
	for len(scopes) <= maximumOAuth2Scopes {
		scopes = append(scopes, fmt.Sprintf("extra_%d:read", len(scopes)))
	}
	if _, err := NormalizeOAuth2Requirement(&OAuth2Requirement{Provider: "mcp", Subject: OAuth2SubjectUser, Scopes: scopes}); err == nil {
		t.Fatal("more than the limit was accepted")
	}
}
