// Talking HTTP to a provider: building the endpoint and body, the attempt and
// its retry budget, and reading what came back.
package common

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/beckn-one/beckn-onix/pkg/log"
	"github.com/beckn-one/beckn-onix/pkg/model"
	"github.com/beckn-one/beckn-onix/pkg/plugin/implementation/internal/common/util"
	"github.com/beckn-one/beckn-onix/pkg/telemetry"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// call makes the upstream request the plan describes, retrying within util.Budget.
func (s *Step) call(ctx context.Context, auth *authenticator, session sessionCredential, baseURL string, call model.ActionPlan, mapped []byte) ([]byte, error) {
	endpoint, err := util.BuildEndpoint(baseURL, call, mapped)
	if err != nil {
		return nil, err
	}

	timeout, retries := util.Budget(call)
	if d := time.Duration(call.TimeoutMs) * time.Millisecond; d > timeout {
		log.Warnf(ctx, "registry asks for a %v timeout; using the %v ceiling", d, timeout)
	}
	if call.RetryMax > retries {
		log.Warnf(ctx, "registry asks for %d retries; using the %d ceiling",
			call.RetryMax, retries)
	}
	attempts := retries + 1

	var lastErr error
	var made int
	// final is set when the provider's answer ended the loop: that answer is
	// the result, even if the caller left at the same moment.
	var final bool
	for attempt := 1; attempt <= attempts; attempt++ {
		// Checked before the call, so a cancelled request costs nothing -- and
		// before counting it, so an attempt that never ran is not reported.
		if ctx.Err() != nil {
			break
		}
		made = attempt

		body, err := s.attempt(ctx, auth, session, call, endpoint, mapped, timeout)
		if err == nil {
			return body, nil
		}
		lastErr = s.redact(err)
		log.Warnf(ctx, "attempt %d/%d failed: %v", attempt, attempts, lastErr)

		// A 4xx, an unbuildable request and an unreadable credential fail
		// identically however often they are tried. Retrying the credential
		// case is the worst: it reports a missing environment variable as the
		// provider being down.
		if util.IsPermanent(err) {
			final = true
			break
		}
		if attempt < attempts {
			if err := util.Sleep(ctx, util.Backoff(attempt)); err != nil {
				break
			}
		}
	}
	word := "attempts"
	if made == 1 {
		word = "attempt"
	}
	// The request ended (a caller that left, or a deadline) before the retries
	// were done. That is not the provider failing, so it is not a 502, and the
	// context's own error stays classifiable. What the provider did answer, if
	// anything, is kept beside it.
	if ended := ctx.Err(); ended != nil && !final {
		if lastErr == nil || errors.Is(lastErr, context.Canceled) || errors.Is(lastErr, context.DeadlineExceeded) {
			return nil, model.NewCodedErr(http.StatusGatewayTimeout, util.CodeUpstreamUnavailable,
				fmt.Errorf("request ended after %d %s, before the provider answered: %w", made, word, ended))
		}
		return nil, model.NewCodedErr(http.StatusGatewayTimeout, util.CodeUpstreamUnavailable,
			fmt.Errorf("request ended after %d %s: %w; the provider's last answer: %w", made, word, ended, lastErr))
	}
	return nil, model.NewCodedErr(http.StatusBadGateway, util.CodeUpstreamUnavailable,
		fmt.Errorf("provider did not answer after %d %s: %w", made, word, lastErr))
}

// attempt makes one upstream request.
func (s *Step) attempt(ctx context.Context, auth *authenticator, session sessionCredential, call model.ActionPlan, endpoint string, mapped []byte, timeout time.Duration) ([]byte, error) {
	attemptCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	method := util.CanonicalMethod(call.Method)
	mapped, err := s.withBodyCredential(attemptCtx, auth, method, mapped)
	if err != nil {
		return nil, err
	}
	// Named apart from the response body read further down, and asked for
	// once: the header below describes whatever this is.
	sending := util.RequestBody(method, mapped, call.SendsBody)
	req, err := http.NewRequestWithContext(attemptCtx, method, endpoint, sending)
	if err != nil {
		return nil, util.DoNotRetry(fmt.Errorf("could not build the request: %w", err))
	}
	req.Header.Set("User-Agent", util.UserAgent)
	// Described only when one is actually sent. A call whose entire request
	// went into the query string has no body, and announcing a JSON one it
	// does not have is a claim some upstreams act on.
	if sending != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if err := s.authenticate(auth, session, req); err != nil {
		// Already classified at the source. A missing environment variable is
		// configuration and marked permanent there; an oauth2 exchange that
		// could not reach the issuer is weather and is not, so the retry budget
		// covers the token endpoint exactly as it covers the provider.
		return nil, err
	}

	// The URL as it went on the wire, credential removed. At info because this
	// is the line that answers "what did we ask, and what came back".
	requested := s.redactString(req.URL.String())

	tracer := otel.Tracer(telemetry.ScopeName, trace.WithInstrumentationVersion(telemetry.ScopeVersion))
	httpCtx, httpSpan := tracer.Start(attemptCtx, "http "+call.Path)
	defer httpSpan.End()
	httpSpan.SetAttributes(util.CallAttributes(ctx, auth.cfg.Provider, method, requested)...)
	if sending != nil {
		httpSpan.SetAttributes(util.BodyAttribute("http.request.body", []byte(s.redactString(string(mapped))))...)
	}
	req = req.WithContext(httpCtx)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		httpSpan.RecordError(err)
		httpSpan.SetStatus(codes.Error, "transport_error")
		httpSpan.SetAttributes(util.Outcome(util.OutcomeError, util.TransportErrorType(err))...)
		return nil, err
	}
	defer resp.Body.Close()
	httpSpan.SetAttributes(attribute.Int("http.response.status_code", resp.StatusCode))

	body, err := io.ReadAll(io.LimitReader(resp.Body, s.config.MaxResponseBytes+1))
	if err != nil {
		httpSpan.SetAttributes(util.Outcome(util.OutcomeError, util.ErrorTypeNetwork)...)
		return nil, fmt.Errorf("could not read the response: %w", err)
	}
	httpSpan.SetAttributes(util.BodyAttribute("http.response.body", []byte(s.redactString(string(body))))...)
	log.Infof(ctx, "%s %s -> %s, %d bytes", method, requested, resp.Status, len(body))
	if int64(len(body)) > s.config.MaxResponseBytes {
		// Asking again will not make the answer smaller.
		return nil, util.DoNotRetry(fmt.Errorf("response exceeds the %d byte limit", s.config.MaxResponseBytes))
	}
	if auth.cfg.isAnswer(resp.StatusCode) {
		log.Infof(ctx, "provider %s answered %s for %s %s; configured as an answer, so it is mapped",
			auth.cfg.Provider, resp.Status, method, requested)
		httpSpan.SetAttributes(util.Outcome(util.OutcomeSuccess, "")...)
		return body, nil
	}
	// Any 2xx, not 200 alone: 202, 204 and 201 are all legitimate answers. 3xx
	// does not reach here, since the client follows redirects.
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		// The body is logged, not returned. It would go into a signed 502, and
		// a failure body may hold a stack trace or an internal hostname. The
		// status is the caller's business; the body is the operator's.
		//
		// Redacted on the way to the log too: a rejected request is often
		// quoted back, credential and all.
		log.Warnf(ctx, "provider returned %s for %s %s: %s",
			resp.Status, method, requested, s.explainRedacted(body))
		httpSpan.SetStatus(codes.Error, resp.Status)
		httpSpan.SetAttributes(util.Outcome(util.OutcomeError, util.ErrorTypeHTTP)...)

		// A held token the provider has stopped accepting is dropped, so the
		// next call exchanges a fresh one.
		//
		// This is what keeps a wrong tokenTtl from being an outage. The
		// lifetime is an operator's ESTIMATE -- the endpoint states no expiry
		// -- so a too-generous one leaves a dead token cached, and without this
		// every call would fail until it lapsed. One request pays; the next
		// recovers.
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			s.forgetToken(auth)
		}

		err := fmt.Errorf("provider returned %s", resp.Status)
		// 5xx and 429 ask to be tried again. Every other 4xx is a statement
		// about the request, which will not improve.
		if resp.StatusCode < http.StatusInternalServerError && resp.StatusCode != http.StatusTooManyRequests {
			return nil, util.DoNotRetry(err)
		}
		return nil, err
	}
	httpSpan.SetAttributes(util.AnswerOutcome(body)...)
	return body, nil
}
