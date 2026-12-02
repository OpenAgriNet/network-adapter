package common

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/beckn-one/beckn-onix/pkg/model"
	"github.com/beckn-one/beckn-onix/pkg/plugin/implementation/internal/common/util"
)

// bodyForAction is bodyFor with the action named, because the whole point here
// is that two actions on ONE binding send two different credentials.
func bodyForAction(provider, capability, action string) string {
	return fmt.Sprintf(`{
	  "context": { "version": "2.0.0", "action": %q, "transactionId": "txn-1",
	               "receiverId": "oan.test" },
	  "message": { "contract": { "commitments": [{
	    "resources": [{ "resourceAttributes": { "@type": %q } }],
	    "offer": { "provider": { "id": %q } }
	  }] } }
	}`, action, capability, provider)
}

// planForActions serves more than the one action planFor does.
func planForActions(provider, capability, baseURL string, actions ...string) *model.ProviderRecord {
	plan := &model.ProviderRecord{
		BindingKey:     provider + "|" + capability,
		ParticipantID:  provider,
		CapabilityCode: capability,
		BaseURL:        baseURL,
		Actions:        map[string]model.ActionPlan{},
	}
	for _, a := range actions {
		plan.Actions[a] = model.ActionPlan{Method: http.MethodGet, Path: "/x",
			Mappings: testMappingRef, TimeoutMs: 2000}
	}
	return plan
}

// THE WHOLE POINT OF credentialFrom. PMFBY's grievance capability spans two
// systems behind two logins: the OTP that opens a grievance is answered by
// NIC, and the grievance itself is filed and read on FGMS. Per-binding auth
// cannot express it, because both are one binding -- configuring the OTP's
// login took the filing's away, and PMFBY answered 403.
func TestOneBindingSendsADifferentCredentialPerAction(t *testing.T) {
	t.Setenv("TEST_CF_FGMS", "fgms-secret")
	t.Setenv("TEST_CF_NIC", "nic-secret")

	const (
		provider  = "pmfby"
		grievance = "openagrinet:Grievance"
		insurance = "openagrinet:SchemeApplication"
	)

	seen := map[string]string{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen["Authorization"] = r.Header.Get("Authorization")
		seen["token"] = r.Header.Get("token")
		fmt.Fprint(w, `{}`)
	}))
	defer upstream.Close()

	cfg := &Config{
		BindingKeys: []string{provider + "|" + grievance, provider + "|" + insurance},
		AuthByProvider: map[string]*AuthProfile{
			provider + "|" + grievance: {Scheme: util.AuthSchemeHeader,
				HeaderName: "Authorization", HeaderValueEnv: "TEST_CF_FGMS"},
			provider + "|" + insurance: {Scheme: util.AuthSchemeHeader,
				HeaderName: "token", HeaderValueEnv: "TEST_CF_NIC"},
		},
		CredentialFrom: map[string]map[string]string{
			provider + "|" + grievance: {"init": provider + "|" + insurance},
		},
	}
	plans := map[string]*model.ProviderRecord{
		provider + "|" + grievance: planForActions(provider, grievance, upstream.URL, "init", "select"),
		provider + "|" + insurance: planForActions(provider, insurance, upstream.URL, "init", "select"),
	}
	step, closer, err := New(context.Background(), nil, &routingRegistry{plans: plans},
		&stubMapper{requestResult: []byte(`{}`), responseResult: []byte(`{"ok":true}`)}, nil, cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = closer() })

	// init borrows the NIC login.
	if _, err := runStep(t, step, bodyForAction(provider, grievance, "init")); err != nil {
		t.Fatalf("grievance init: %v", err)
	}
	if seen["token"] != "nic-secret" {
		t.Errorf("init sent token %q, want the borrowed NIC credential", seen["token"])
	}
	if seen["Authorization"] != "" {
		t.Errorf("init also sent Authorization %q, want nothing", seen["Authorization"])
	}

	// Every other action keeps the binding's own login. This half is what
	// stops the fix from breaking grievance filing and tracking.
	seen = map[string]string{}
	if _, err := runStep(t, step, bodyForAction(provider, grievance, "select")); err != nil {
		t.Fatalf("grievance select: %v", err)
	}
	if seen["Authorization"] != "fgms-secret" {
		t.Errorf("select sent Authorization %q, want the binding's own credential", seen["Authorization"])
	}
	if seen["token"] != "" {
		t.Errorf("select also sent token %q, want nothing", seen["token"])
	}
}

// A lender that carries no profile is a typo that would silently send the
// wrong credential, so it is refused at startup rather than at the farmer.
func TestCredentialFromRefusesALenderWithNoProfile(t *testing.T) {
	t.Setenv("TEST_CF_FGMS", "fgms-secret")
	const provider, grievance = "pmfby", "openagrinet:Grievance"
	cfg := &Config{
		BindingKeys: []string{provider + "|" + grievance},
		AuthByProvider: map[string]*AuthProfile{
			provider + "|" + grievance: {Scheme: util.AuthSchemeHeader,
				HeaderName: "Authorization", HeaderValueEnv: "TEST_CF_FGMS"},
		},
		CredentialFrom: map[string]map[string]string{
			provider + "|" + grievance: {"init": provider + "|openagrinet:Typo"},
		},
	}
	if err := newForAuth(t, cfg, "http://127.0.0.1:1"); err == nil {
		t.Fatal("a lender with no credential profile was accepted")
	}
}

func TestParseCredentialOverrides(t *testing.T) {
	overrides, rest, err := ParseCredentialOverrides(map[string]string{
		"credentialFrom-pmfby|openagrinet:Grievance": "init=pmfby|openagrinet:SchemeApplication, confirm=pmfby|openagrinet:SchemeApplication",
		"headerName-pmfby":                           "Authorization",
	})
	if err != nil {
		t.Fatalf("ParseCredentialOverrides: %v", err)
	}
	got := overrides["pmfby|openagrinet:Grievance"]
	for _, action := range []string{"init", "confirm"} {
		if got[action] != "pmfby|openagrinet:SchemeApplication" {
			t.Errorf("%s borrows %q, want the insurance binding", action, got[action])
		}
	}
	if rest["headerName-pmfby"] != "Authorization" {
		t.Error("an unrelated setting was eaten instead of passed on to auth")
	}
	if _, ok := rest["credentialFrom-pmfby|openagrinet:Grievance"]; ok {
		t.Error("credentialFrom was left in rest, where ParseProviderAuth would refuse it")
	}
	if _, _, err := ParseCredentialOverrides(map[string]string{
		"credentialFrom-pmfby|openagrinet:Grievance": "init",
	}); err == nil {
		t.Error("a value that is not action=bindingKey was accepted")
	}
}

// A provider that answers "yes, that OTP was right" and nothing else still
// buys a session. PMFBY's verifyMobile does exactly that -- {"verified":true}
// with no token anywhere in it -- and a boolean used to be dropped, so the
// farmer answered their OTP correctly and the filing was refused for want of
// a session that was never kept.
func TestAVerificationFlagIsASession(t *testing.T) {
	if got := asText(true); got != "true" {
		t.Errorf("asText(true) = %q, want a token", got)
	}
	// The load-bearing half. keepSession runs on the upstream answer BEFORE
	// the response mapping, so a refusal reaches it too; a non-empty token
	// here would let a farmer who failed verification file anyway.
	if got := asText(false); got != "" {
		t.Errorf("asText(false) = %q, want no token at all", got)
	}
}
