package util

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/beckn-one/beckn-onix/pkg/model"
	"github.com/beckn-one/beckn-onix/pkg/telemetry"
	"go.opentelemetry.io/otel/attribute"
)

func attributeMap(attrs []attribute.KeyValue) map[string]string {
	values := make(map[string]string, len(attrs))
	for _, kv := range attrs {
		values[string(kv.Key)] = kv.Value.Emit()
	}
	return values
}

func TestCallAttributesCarryTheRequestAndTheCall(t *testing.T) {
	ctx := context.WithValue(context.Background(), model.ContextKeyTxnID, "txn-1")
	ctx = context.WithValue(ctx, model.ContextKeyMsgID, "msg-1")
	ctx = WithCallLabels(ctx, "select", "mausamgram|openagrinet:AgricultureResource")

	got := attributeMap(CallAttributes(ctx, "mausamgram", "POST", "https://provider.example/get-daily"))

	want := map[string]string{
		"transaction_id":      "txn-1",
		"message_id":          "msg-1",
		"beckn.action":        "select",
		"binding_key":         "mausamgram|openagrinet:AgricultureResource",
		"provider":            "mausamgram",
		"http.request.method": "POST",
		"url.full":            "https://provider.example/get-daily",
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s = %q, want %q", key, got[key], value)
		}
	}
}

func TestCallAttributesWithoutLabelsLeaveThemEmpty(t *testing.T) {
	got := attributeMap(CallAttributes(context.Background(), "imd", "GET", "https://provider.example"))

	if got["beckn.action"] != "" || got["binding_key"] != "" || got["transaction_id"] != "" {
		t.Errorf("unlabelled call got %v, want empty action, binding key and ids", got)
	}
}

func TestOutcomeAddsErrorTypeOnlyWhenGiven(t *testing.T) {
	success := attributeMap(Outcome(OutcomeSuccess, ""))
	if _, ok := success["error.type"]; ok || success["outcome"] != OutcomeSuccess {
		t.Errorf("success = %v, want outcome only", success)
	}

	failed := attributeMap(Outcome(OutcomeError, ErrorTypeHTTP))
	if failed["outcome"] != OutcomeError || failed["error.type"] != ErrorTypeHTTP {
		t.Errorf("failure = %v, want outcome and error type", failed)
	}
}

func TestAnswerOutcome(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		outcome   string
		errorType string
	}{
		{"empty body", "  \n", OutcomeError, ErrorTypeEmpty},
		{"errors listed", `{"errors":[{"code":"X"}]}`, OutcomeError, ErrorTypeProvider},
		{"empty errors list", `{"errors":[],"data":1}`, OutcomeSuccess, ""},
		{"plain answer", `{"data":1}`, OutcomeSuccess, ""},
		{"not json", "ok", OutcomeSuccess, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := attributeMap(AnswerOutcome([]byte(tt.body)))
			if got["outcome"] != tt.outcome || got["error.type"] != tt.errorType {
				t.Errorf("got %v, want outcome %q error.type %q", got, tt.outcome, tt.errorType)
			}
		})
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

var _ net.Error = timeoutError{}

func TestTransportErrorType(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"deadline", fmt.Errorf("call: %w", context.DeadlineExceeded), ErrorTypeTimeout},
		{"network timeout", fmt.Errorf("dial: %w", timeoutError{}), ErrorTypeTimeout},
		{"refused", errors.New("connection refused"), ErrorTypeNetwork},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := TransportErrorType(tt.err); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRefusalOutcome(t *testing.T) {
	business := attributeMap(RefusalOutcome("BIZ_NOT_FOUND"))
	if business["outcome"] != OutcomeRejected || business["error.type"] != "BIZ_NOT_FOUND" {
		t.Errorf("business refusal = %v, want rejected", business)
	}

	other := attributeMap(RefusalOutcome("SCH_INVALID"))
	if other["outcome"] != OutcomeError || other["error.type"] != "SCH_INVALID" {
		t.Errorf("other refusal = %v, want error", other)
	}
}

func TestBodyAttribute(t *testing.T) {
	previous := telemetry.SpanBodyBytes()
	t.Cleanup(func() { telemetry.SetSpanBodyBytes(previous) })

	telemetry.SetSpanBodyBytes(4)
	got := attributeMap(BodyAttribute("http.response.body", []byte("abcdefgh")))
	if !strings.HasPrefix(got["http.response.body"], "abcd ...[cut, 4 more bytes]") {
		t.Errorf("cut body = %q", got["http.response.body"])
	}

	if attrs := BodyAttribute("http.response.body", nil); attrs != nil {
		t.Errorf("empty body gave %v, want none", attrs)
	}

	telemetry.SetSpanBodyBytes(0)
	if attrs := BodyAttribute("http.response.body", []byte("abc")); attrs != nil {
		t.Errorf("limit 0 gave %v, want none", attrs)
	}
}
