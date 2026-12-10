package util

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/beckn-one/beckn-onix/pkg/model"
	"github.com/beckn-one/beckn-onix/pkg/telemetry"
	"go.opentelemetry.io/otel/attribute"
)

// Outcomes and error types use the words the dashboard already shows for
// v1 provider calls, so v2 rows read the same.
const (
	OutcomeSuccess  = "success"
	OutcomeRejected = "rejected"
	OutcomeError    = "error"

	ErrorTypeHTTP     = "http_error"
	ErrorTypeTimeout  = "timeout"
	ErrorTypeNetwork  = "network_error"
	ErrorTypeEmpty    = "empty_response"
	ErrorTypeProvider = "provider_error"
)

type callLabelsKey struct{}

type callLabels struct {
	action     string
	bindingKey string
}

// WithCallLabels records which Beckn request the provider calls made under ctx
// serve, so each call's span can be matched back to it.
func WithCallLabels(ctx context.Context, action, bindingKey string) context.Context {
	return context.WithValue(ctx, callLabelsKey{}, callLabels{action: action, bindingKey: bindingKey})
}

// CallAttributes describes one provider call for its span.
func CallAttributes(ctx context.Context, provider, method, url string) []attribute.KeyValue {
	labels, _ := ctx.Value(callLabelsKey{}).(callLabels)
	return append(RequestIDs(ctx),
		attribute.String("beckn.action", labels.action),
		attribute.String("binding_key", labels.bindingKey),
		attribute.String("provider", provider),
		attribute.String("http.request.method", method),
		attribute.String("url.full", url),
	)
}

// RequestIDs are the Beckn ids of the request ctx serves.
func RequestIDs(ctx context.Context) []attribute.KeyValue {
	txnID, _ := ctx.Value(model.ContextKeyTxnID).(string)
	msgID, _ := ctx.Value(model.ContextKeyMsgID).(string)
	return []attribute.KeyValue{
		attribute.String("transaction_id", txnID),
		attribute.String("message_id", msgID),
	}
}

// Outcome is the span's verdict on a call; errorType is empty on success.
func Outcome(outcome, errorType string) []attribute.KeyValue {
	if errorType == "" {
		return []attribute.KeyValue{attribute.String("outcome", outcome)}
	}
	return []attribute.KeyValue{attribute.String("outcome", outcome), attribute.String("error.type", errorType)}
}

// AnswerOutcome judges a 2xx answer as v1 did: empty, or listing errors, is a
// failed call even though the status says otherwise.
func AnswerOutcome(body []byte) []attribute.KeyValue {
	if len(bytes.TrimSpace(body)) == 0 {
		return Outcome(OutcomeError, ErrorTypeEmpty)
	}
	var answer struct {
		Errors []json.RawMessage `json:"errors"`
	}
	if json.Unmarshal(body, &answer) == nil && len(answer.Errors) > 0 {
		return Outcome(OutcomeError, ErrorTypeProvider)
	}
	return Outcome(OutcomeSuccess, "")
}

// TransportErrorType tells a call that ran out of time from one that never
// connected.
func TransportErrorType(err error) string {
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return ErrorTypeTimeout
	}
	return ErrorTypeNetwork
}

// RefusalOutcome reads a mapping's refusal code: BIZ_ means the provider
// answered and said no, anything else means it could not serve the request.
func RefusalOutcome(code string) []attribute.KeyValue {
	if strings.HasPrefix(code, "BIZ_") {
		return Outcome(OutcomeRejected, code)
	}
	return Outcome(OutcomeError, code)
}

// BodyAttribute puts a call's body on its span, cut to the configured size so
// one large answer cannot bloat the trace. None when empty or turned off.
func BodyAttribute(key string, body []byte) []attribute.KeyValue {
	limit := telemetry.SpanBodyBytes()
	if limit <= 0 || len(body) == 0 {
		return nil
	}
	if len(body) <= limit {
		return []attribute.KeyValue{attribute.String(key, string(body))}
	}
	cut := strings.ToValidUTF8(string(body[:limit]), "")
	return []attribute.KeyValue{attribute.String(key,
		fmt.Sprintf("%s ...[cut, %d more bytes]", cut, len(body)-limit))}
}
