package common

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func userAgentStep(t *testing.T, tokenAgent, providerAgent *string) *Step {
	t.Helper()
	token := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*tokenAgent = r.Header.Get("User-Agent")
		fmt.Fprint(w, `{"data":{"token":"kcc-token"}}`)
	}))
	t.Cleanup(token.Close)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*providerAgent = r.Header.Get("User-Agent")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	t.Cleanup(provider.Close)

	return newStep(t, &stubRegistry{plan: testPlan(provider.URL, http.MethodPost)},
		&stubMapper{requestResult: []byte(`{}`), responseResult: []byte(`{"a":1}`)},
		func(c *Config) {
			profile := kccTokenProfile(token.URL)
			if err := profile.validate(); err != nil {
				t.Fatalf("profile does not validate: %v", err)
			}
			c.setProviderAuth(profile)
		})
}

func TestTokenLoginSendsTheAdapterUserAgent(t *testing.T) {
	t.Setenv("TEST_KCC_USER", "vistaar")
	t.Setenv("TEST_KCC_SECRET", "the-password")

	var tokenAgent, providerAgent string
	step := userAgentStep(t, &tokenAgent, &providerAgent)
	if _, err := runStep(t, step, selectBody); err != nil {
		t.Fatalf("Run() returned an unexpected error: %v", err)
	}
	if tokenAgent != "network-adapter" {
		t.Errorf("token endpoint saw User-Agent %q, want %q", tokenAgent, "network-adapter")
	}
}

func TestProviderCallSendsTheAdapterUserAgent(t *testing.T) {
	t.Setenv("TEST_KCC_USER", "vistaar")
	t.Setenv("TEST_KCC_SECRET", "the-password")

	var tokenAgent, providerAgent string
	step := userAgentStep(t, &tokenAgent, &providerAgent)
	if _, err := runStep(t, step, selectBody); err != nil {
		t.Fatalf("Run() returned an unexpected error: %v", err)
	}
	if providerAgent != "network-adapter" {
		t.Errorf("provider saw User-Agent %q, want %q", providerAgent, "network-adapter")
	}
}
