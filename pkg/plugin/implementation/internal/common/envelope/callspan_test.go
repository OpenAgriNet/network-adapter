package envelope

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/beckn-one/beckn-onix/pkg/model"
	"github.com/beckn-one/beckn-onix/pkg/plugin/implementation/internal/common/util"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func postAndRecord(t *testing.T, status int, body string) map[attribute.Key]attribute.Value {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	t.Cleanup(func() { otel.SetTracerProvider(previous) })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(server.Close)

	ctx := context.WithValue(t.Context(), model.ContextKeyTxnID, "txn-1")
	ctx = context.WithValue(ctx, model.ContextKeyMsgID, "msg-1")
	ctx = util.WithCallLabels(ctx, "status", "pmkisan|openagrinet:SchemeApplication")
	_, _ = Post(ctx, NewClient(), "pmkisan", "OTP verification", server.URL, "/ChatbotOTPVerified", 0, []byte(`{}`))

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("got %d spans, want 1", len(spans))
	}
	got := map[attribute.Key]attribute.Value{}
	for _, kv := range spans[0].Attributes() {
		got[kv.Key] = kv.Value
	}
	return got
}

func TestASealedCallSpanDescribesTheCall(t *testing.T) {
	got := postAndRecord(t, http.StatusOK, `{"d":{"output":"x"}}`)

	want := map[attribute.Key]string{
		"transaction_id":      "txn-1",
		"message_id":          "msg-1",
		"beckn.action":        "status",
		"binding_key":         "pmkisan|openagrinet:SchemeApplication",
		"provider":            "pmkisan",
		"http.request.method": http.MethodPost,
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

func TestASealedCallSpanMarksAnErrorStatus(t *testing.T) {
	got := postAndRecord(t, http.StatusInternalServerError, `oops`)

	if got["outcome"].AsString() != "error" || got["error.type"].AsString() != "http_error" {
		t.Errorf("outcome, error.type = %q, %q; want error, http_error",
			got["outcome"].AsString(), got["error.type"].AsString())
	}
}

func TestASealedCallSpanCarriesWhatWasSentAndAnswered(t *testing.T) {
	got := postAndRecord(t, http.StatusOK, `{"d":{"output":"x"}}`)

	if got["http.request.body"].AsString() != `{}` {
		t.Errorf("http.request.body = %q, want the sealed body sent", got["http.request.body"].AsString())
	}
	if got["http.response.body"].AsString() != `{"d":{"output":"x"}}` {
		t.Errorf("http.response.body = %q, want the provider's answer", got["http.response.body"].AsString())
	}
}
