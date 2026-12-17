package Grievance

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/beckn-one/beckn-onix/pkg/model"
	"github.com/beckn-one/beckn-onix/pkg/plugin/implementation/internal/common"
)

// insuranceBlock is PMFBY insurance's provider block: a follow-up with no
// envelope, read by GET, keyed by query parameter.
func insuranceBlock() map[string]string {
	const key = "pmfby|openagrinet:SchemeApplication"
	return map[string]string{
		"followUpPath-" + key:      "/api/v1/services/services/farmerMobileExists",
		"followUpField-" + key:     "_farmer",
		"followUpActions-" + key:   "confirm",
		"followUpMethod-" + key:    "GET",
		"followUpQuery-" + key:     "mobile=message.contract.commitments[0].commitmentAttributes.mobile,authToken=env:TEST_PMFBY_AUTH_TOKEN",
		"followUpWhen-" + key:      "data.verified=true",
		"followUpTimeoutMs-" + key: "5000",
		"authScheme-pmfby":         "none",
	}
}

// THE WHOLE POINT OF THE GET FOLLOW-UP. PMFBY's verifyMobile answers that the
// farmer owns the mobile and nothing else; every policy and claim read needs a
// farmerID only farmerMobileExists can produce. v1 makes the same second call.
func TestAGetFollowUpFetchesWhatTheFirstCallDidNotReturn(t *testing.T) {
	t.Setenv("TEST_PMFBY_AUTH_TOKEN", "test-auth-token")

	var seenPath, seenMobile, seenToken, seenMethod string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath, seenMethod = r.URL.Path, r.Method
		seenMobile = r.URL.Query().Get("mobile")
		seenToken = r.URL.Query().Get("authToken")
		fmt.Fprint(w, `{"status":true,"data":{"result":{"farmerID":"0E480EAF-6CEF-4753-A629-85061605C3B4"}}}`)
	}))
	defer upstream.Close()

	parsed, _, err := ParseEnvelopes(insuranceBlock())
	if err != nil {
		t.Fatalf("ParseEnvelopes() = %v", err)
	}
	wrapped, ok := parsed.Envelopes["pmfby|openagrinet:SchemeApplication"].(*followUp)
	if !ok {
		t.Fatal("the block did not produce a follow-up")
	}

	beckn := map[string]any{"message": map[string]any{"contract": map[string]any{
		"commitments": []any{map[string]any{"commitmentAttributes": map[string]any{
			"mobile": "9999999999",
		}}},
	}}}
	exchange := common.Exchange{
		Action: "confirm",
		Beckn:  beckn,
		Plan:   &model.ProviderRecord{BaseURL: upstream.URL},
	}

	_, open, err := wrapped.Seal(context.Background(), exchange, []byte(`{}`))
	if err != nil {
		t.Fatalf("Seal() = %v", err)
	}

	// What PMFBY actually answers: verified as a JSON BOOLEAN, no farmerID.
	// A gate reading strings only would never fire on this, the follow-up
	// would be skipped in silence, and the reads would stay refused.
	answered, err := open(context.Background(), []byte(`{"status":true,"data":{"verified":true}}`))
	if err != nil {
		t.Fatalf("opener = %v", err)
	}

	if seenMethod != http.MethodGet {
		t.Errorf("follow-up used %s, want GET", seenMethod)
	}
	if seenPath != "/api/v1/services/services/farmerMobileExists" {
		t.Errorf("follow-up asked %q", seenPath)
	}
	if seenMobile != "9999999999" {
		t.Errorf("mobile sent as %q, want it read from the request", seenMobile)
	}
	if seenToken != "test-auth-token" {
		t.Errorf("authToken sent as %q, want it read from the environment", seenToken)
	}

	var got map[string]any
	if err := json.Unmarshal(answered, &got); err != nil {
		t.Fatalf("answer is not JSON: %v", err)
	}
	farmer, _ := got["_farmer"].(map[string]any)
	data, _ := farmer["data"].(map[string]any)
	result, _ := data["result"].(map[string]any)
	if result["farmerID"] != "0E480EAF-6CEF-4753-A629-85061605C3B4" {
		t.Errorf("_farmer did not carry the farmerID: %v", got["_farmer"])
	}
}

// A refused OTP must not fetch anybody's farmer id.
func TestAGetFollowUpDoesNotFireWhenTheFirstCallWasRefused(t *testing.T) {
	t.Setenv("TEST_PMFBY_AUTH_TOKEN", "test-auth-token")

	called := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		fmt.Fprint(w, `{}`)
	}))
	defer upstream.Close()

	parsed, _, err := ParseEnvelopes(insuranceBlock())
	if err != nil {
		t.Fatalf("ParseEnvelopes() = %v", err)
	}
	wrapped := parsed.Envelopes["pmfby|openagrinet:SchemeApplication"].(*followUp)
	exchange := common.Exchange{Action: "confirm", Beckn: map[string]any{},
		Plan: &model.ProviderRecord{BaseURL: upstream.URL}}

	_, open, err := wrapped.Seal(context.Background(), exchange, []byte(`{}`))
	if err != nil {
		t.Fatalf("Seal() = %v", err)
	}
	if _, err := open(context.Background(), []byte(`{"status":false,"data":{"verified":false},"error":"OTP did not match try again"}`)); err != nil {
		t.Fatalf("opener = %v", err)
	}
	if called {
		t.Error("a refused OTP still fetched the farmer id")
	}
}

// A GET follow-up needs no envelope, and the ones that POST still do.
func TestAGetFollowUpNeedsNoEnvelope(t *testing.T) {
	if _, _, err := ParseEnvelopes(insuranceBlock()); err != nil {
		t.Errorf("a GET follow-up with no envelope was refused: %v", err)
	}
}
