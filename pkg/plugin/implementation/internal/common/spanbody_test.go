package common

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/beckn-one/beckn-onix/pkg/telemetry"
)

func withSpanBodyBytes(t *testing.T, limit int) {
	t.Helper()
	previous := telemetry.SpanBodyBytes()
	telemetry.SetSpanBodyBytes(limit)
	t.Cleanup(func() { telemetry.SetSpanBodyBytes(previous) })
}

func runBodyCall(t *testing.T, method, answer string) map[string]string {
	t.Helper()
	recorder := recordSpans(t)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, answer)
	}))
	t.Cleanup(provider.Close)
	step := newStep(t, &stubRegistry{plan: testPlan(provider.URL, method)},
		&stubMapper{requestResult: []byte(`{"lat":19.99}`), responseResult: []byte(`{"a":1}`)})

	if err := runStepWithIDs(t, step, selectBody, "txn-1", "msg-1"); err != nil {
		t.Fatalf("Run() returned an unexpected error: %v", err)
	}
	calls := providerCallSpans(recorder)
	if len(calls) != 1 {
		t.Fatalf("got %d provider-call spans, want 1", len(calls))
	}
	found := map[string]string{}
	for key, value := range spanAttributes(calls[0]) {
		found[string(key)] = value.Emit()
	}
	return found
}

func TestProviderCallSpanCarriesWhatWasSentAndAnswered(t *testing.T) {
	withSpanBodyBytes(t, 16384)

	got := runBodyCall(t, http.MethodPost, `{"forecast":[1,2]}`)

	if got["http.request.body"] != `{"lat":19.99}` {
		t.Errorf("http.request.body = %q, want the body sent to the provider", got["http.request.body"])
	}
	if got["http.response.body"] != `{"forecast":[1,2]}` {
		t.Errorf("http.response.body = %q, want the provider's answer", got["http.response.body"])
	}
}

func TestProviderCallSpanHasNoRequestBodyForAQueryStringCall(t *testing.T) {
	withSpanBodyBytes(t, 16384)

	got := runBodyCall(t, http.MethodGet, `{"forecast":[1,2]}`)

	if body, ok := got["http.request.body"]; ok {
		t.Errorf("http.request.body = %q, want none when everything went in the query string", body)
	}
	if got["http.response.body"] != `{"forecast":[1,2]}` {
		t.Errorf("http.response.body = %q, want the provider's answer", got["http.response.body"])
	}
}

func TestProviderCallSpanCutsABodyAtTheConfiguredSize(t *testing.T) {
	withSpanBodyBytes(t, 8)

	got := runBodyCall(t, http.MethodGet, `{"forecast":[1,2,3,4,5]}`)

	body := got["http.response.body"]
	if !strings.HasPrefix(body, `{"foreca`) || strings.Contains(body, "[1,2") {
		t.Errorf("http.response.body = %q, want only the first 8 bytes of the answer", body)
	}
	if !strings.Contains(body, "16 more bytes") {
		t.Errorf("http.response.body = %q, want it to say how much was cut", body)
	}
}

func TestProviderCallSpanCarriesNoBodiesWhenTurnedOff(t *testing.T) {
	withSpanBodyBytes(t, 0)

	got := runBodyCall(t, http.MethodPost, `{"forecast":[1,2]}`)

	for _, key := range []string{"http.request.body", "http.response.body"} {
		if body, ok := got[key]; ok {
			t.Errorf("%s = %q, want no body with the limit at 0", key, body)
		}
	}
}

func TestProviderCallSpanNeverCarriesTheCredential(t *testing.T) {
	withSpanBodyBytes(t, 16384)
	t.Setenv("TEST_SATHI_KEY", "s3cr3t")
	recorder := recordSpans(t)

	var sent map[string]any
	var calls int
	step := bodyAuthStep(t, http.MethodPost, `{"cropCode":"A0102"}`, &sent, &calls)
	if _, err := runStep(t, step, selectBody); err != nil {
		t.Fatalf("Run() returned an unexpected error: %v", err)
	}

	spans := providerCallSpans(recorder)
	if len(spans) != 1 {
		t.Fatalf("got %d provider-call spans, want 1", len(spans))
	}
	body := spanAttributes(spans[0])["http.request.body"].Emit()
	if strings.Contains(body, "s3cr3t") {
		t.Errorf("http.request.body = %q, want the credential removed", body)
	}
	if !strings.Contains(body, "A0102") {
		t.Errorf("http.request.body = %q, want the rest of what was sent kept", body)
	}
}
