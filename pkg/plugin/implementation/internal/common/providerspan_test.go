package common

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/beckn-one/beckn-onix/pkg/model"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// recordSpans swaps in an in-memory tracer for one test. Not parallel-safe:
// the tracer provider is global.
func recordSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	t.Cleanup(func() { otel.SetTracerProvider(previous) })
	return recorder
}

func providerCallSpans(recorder *tracetest.SpanRecorder) []sdktrace.ReadOnlySpan {
	var calls []sdktrace.ReadOnlySpan
	for _, span := range recorder.Ended() {
		if strings.HasPrefix(span.Name(), "http ") {
			calls = append(calls, span)
		}
	}
	return calls
}

func spanAttributes(span sdktrace.ReadOnlySpan) map[attribute.Key]attribute.Value {
	found := map[attribute.Key]attribute.Value{}
	for _, kv := range span.Attributes() {
		found[kv.Key] = kv.Value
	}
	return found
}

func runStepWithIDs(t *testing.T, step *Step, body, txnID, msgID string) error {
	t.Helper()
	ctx := context.WithValue(t.Context(), model.ContextKeyTxnID, txnID)
	ctx = context.WithValue(ctx, model.ContextKeyMsgID, msgID)
	return step.Run(&model.StepContext{Context: ctx, OwnSubscriberID: "oan.test", Body: []byte(body)})
}

func TestProviderCallSpanDescribesTheCall(t *testing.T) {
	recorder := recordSpans(t)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true}`)
	}))
	t.Cleanup(provider.Close)
	step := newStep(t, &stubRegistry{plan: testPlan(provider.URL, http.MethodGet)},
		&stubMapper{requestResult: []byte(`{"lat":19.99}`), responseResult: []byte(`{"a":1}`)})

	if err := runStepWithIDs(t, step, selectBody, "txn-1", "msg-1"); err != nil {
		t.Fatalf("Run() returned an unexpected error: %v", err)
	}

	calls := providerCallSpans(recorder)
	if len(calls) != 1 {
		t.Fatalf("got %d provider-call spans, want 1", len(calls))
	}
	got := spanAttributes(calls[0])
	want := map[attribute.Key]string{
		"transaction_id":      "txn-1",
		"message_id":          "msg-1",
		"beckn.action":        "select",
		"binding_key":         testBindingKey,
		"provider":            testProvider,
		"http.request.method": http.MethodGet,
		"url.full":            provider.URL + "/get-daily?lat=19.99",
		"outcome":             "success",
	}
	for key, value := range want {
		if got[key].AsString() != value {
			t.Errorf("%s = %q, want %q", key, got[key].AsString(), value)
		}
	}
	if got["http.response.status_code"].AsInt64() != http.StatusOK {
		t.Errorf("http.response.status_code = %d, want 200", got["http.response.status_code"].AsInt64())
	}
}

func providerAnswering(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(server.Close)
	return server
}

func lastProviderCall(t *testing.T, recorder *tracetest.SpanRecorder) map[attribute.Key]attribute.Value {
	t.Helper()
	calls := providerCallSpans(recorder)
	if len(calls) == 0 {
		t.Fatal("no provider-call span was recorded")
	}
	return spanAttributes(calls[len(calls)-1])
}

func assertOutcome(t *testing.T, got map[attribute.Key]attribute.Value, outcome, errorType string) {
	t.Helper()
	if got["outcome"].AsString() != outcome {
		t.Errorf("outcome = %q, want %q", got["outcome"].AsString(), outcome)
	}
	if got["error.type"].AsString() != errorType {
		t.Errorf("error.type = %q, want %q", got["error.type"].AsString(), errorType)
	}
}

func TestProviderCallSpanMarksAnErrorStatusAsAnHTTPError(t *testing.T) {
	recorder := recordSpans(t)
	provider := providerAnswering(t, http.StatusNotFound, `{"message":"no data"}`)
	step := newStep(t, &stubRegistry{plan: testPlan(provider.URL, http.MethodGet)},
		&stubMapper{requestResult: []byte(`{}`), responseResult: []byte(`{"a":1}`)})

	_ = runStepWithIDs(t, step, selectBody, "txn-1", "msg-1")

	got := lastProviderCall(t, recorder)
	assertOutcome(t, got, "error", "http_error")
	if got["http.response.status_code"].AsInt64() != http.StatusNotFound {
		t.Errorf("http.response.status_code = %d, want 404", got["http.response.status_code"].AsInt64())
	}
}

func TestProviderCallSpanMarksEveryRetriedAttempt(t *testing.T) {
	recorder := recordSpans(t)
	provider := providerAnswering(t, http.StatusServiceUnavailable, `busy`)
	step := newStep(t, &stubRegistry{plan: testPlan(provider.URL, http.MethodGet)},
		&stubMapper{requestResult: []byte(`{}`), responseResult: []byte(`{"a":1}`)})

	_ = runStepWithIDs(t, step, selectBody, "txn-1", "msg-1")

	calls := providerCallSpans(recorder)
	if len(calls) != 2 {
		t.Fatalf("got %d provider-call spans, want one per attempt (2)", len(calls))
	}
	for _, call := range calls {
		assertOutcome(t, spanAttributes(call), "error", "http_error")
	}
}

func TestProviderCallSpanMarksAnUnreachableProviderAsANetworkError(t *testing.T) {
	recorder := recordSpans(t)
	provider := providerAnswering(t, http.StatusOK, `{}`)
	provider.Close()
	step := newStep(t, &stubRegistry{plan: testPlan(provider.URL, http.MethodGet)},
		&stubMapper{requestResult: []byte(`{}`), responseResult: []byte(`{"a":1}`)})

	_ = runStepWithIDs(t, step, selectBody, "txn-1", "msg-1")

	assertOutcome(t, lastProviderCall(t, recorder), "error", "network_error")
}

func TestProviderCallSpanMarksAnEmptyAnswerAsAnError(t *testing.T) {
	recorder := recordSpans(t)
	provider := providerAnswering(t, http.StatusOK, ``)
	step := newStep(t, &stubRegistry{plan: testPlan(provider.URL, http.MethodGet)},
		&stubMapper{requestResult: []byte(`{}`), responseResult: []byte(`{"a":1}`)})

	_ = runStepWithIDs(t, step, selectBody, "txn-1", "msg-1")

	assertOutcome(t, lastProviderCall(t, recorder), "error", "empty_response")
}

func TestProviderCallSpanMarksAnAnswerListingErrorsAsAnError(t *testing.T) {
	recorder := recordSpans(t)
	provider := providerAnswering(t, http.StatusOK, `{"errors":[{"message":"bad station"}]}`)
	step := newStep(t, &stubRegistry{plan: testPlan(provider.URL, http.MethodGet)},
		&stubMapper{requestResult: []byte(`{}`), responseResult: []byte(`{"a":1}`)})

	_ = runStepWithIDs(t, step, selectBody, "txn-1", "msg-1")

	assertOutcome(t, lastProviderCall(t, recorder), "error", "provider_error")
}

func TestProviderCallSpanKeepsAnAnswerWithNoErrorsAsSuccess(t *testing.T) {
	recorder := recordSpans(t)
	provider := providerAnswering(t, http.StatusOK, `{"errors":[],"data":1}`)
	step := newStep(t, &stubRegistry{plan: testPlan(provider.URL, http.MethodGet)},
		&stubMapper{requestResult: []byte(`{}`), responseResult: []byte(`{"a":1}`)})

	_ = runStepWithIDs(t, step, selectBody, "txn-1", "msg-1")

	assertOutcome(t, lastProviderCall(t, recorder), "success", "")
}

func runUnderStepSpan(t *testing.T, recorder *tracetest.SpanRecorder, step *Step) sdktrace.ReadOnlySpan {
	t.Helper()
	ctx := context.WithValue(t.Context(), model.ContextKeyTxnID, "txn-1")
	ctx = context.WithValue(ctx, model.ContextKeyMsgID, "msg-1")
	ctx, parent := otel.Tracer("test").Start(ctx, "step")
	_ = step.Run(&model.StepContext{Context: ctx, OwnSubscriberID: "oan.test", Body: []byte(selectBody)})
	parent.End()
	for _, span := range recorder.Ended() {
		if span.Name() == "step" {
			return span
		}
	}
	t.Fatal("the step span was not recorded")
	return nil
}

func TestARefusalTheMappingDeclaresIsRecordedAsRejected(t *testing.T) {
	recorder := recordSpans(t)
	provider := providerAnswering(t, http.StatusOK, `{"status":"N"}`)
	step := newStep(t, &stubRegistry{plan: testPlan(provider.URL, http.MethodGet)},
		&stubMapper{requestResult: []byte(`{}`), responseResult: []byte(
			`{"_error":{"status":404,"code":"BIZ_GENERIC_ERROR","message":"no such farmer"}}`)})

	got := spanAttributes(runUnderStepSpan(t, recorder, step))

	assertOutcome(t, got, "rejected", "BIZ_GENERIC_ERROR")
	if got["message_id"].AsString() != "msg-1" {
		t.Errorf("message_id = %q, want msg-1", got["message_id"].AsString())
	}
}

func TestAnUnavailableRefusalIsRecordedAsAnError(t *testing.T) {
	recorder := recordSpans(t)
	provider := providerAnswering(t, http.StatusOK, `{"sent":false}`)
	step := newStep(t, &stubRegistry{plan: testPlan(provider.URL, http.MethodGet)},
		&stubMapper{requestResult: []byte(`{}`), responseResult: []byte(
			`{"_error":{"status":502,"code":"NET_DOWNSTREAM_UNAVAILABLE","message":"could not send the OTP"}}`)})

	got := spanAttributes(runUnderStepSpan(t, recorder, step))

	assertOutcome(t, got, "error", "NET_DOWNSTREAM_UNAVAILABLE")
}
