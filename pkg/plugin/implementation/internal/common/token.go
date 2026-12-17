// The token exchanges -- oauth2 client_credentials and tokenQuery -- and the
// token each provider holds.
package common

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/beckn-one/beckn-onix/pkg/log"
	"github.com/beckn-one/beckn-onix/pkg/model"
	"github.com/beckn-one/beckn-onix/pkg/plugin/implementation/internal/common/util"
)

// providerToken returns a token to send, exchanging one if the held token has
// expired or there is none.
//
// Scheme-neutral on purpose: it holds a value and an expiry and knows nothing
// about where the token came from or where it is going. oauth2 sends the
// result in a header, tokenQuery in a query parameter, and both want exactly
// this caching.
//
// The lock spans the fetch on purpose: without it a cold start sends every
// concurrent request to the issuer at once. It costs one wait per token
// lifetime.
//
// NOTHING IS CACHED ON FAILURE, so a brief outage at the token endpoint does
// not leave this step holding a failure for a lifetime it never obtained.
func (s *Step) providerToken(ctx context.Context, auth *authenticator) (string, error) {
	if held := auth.token.Load(); held != nil && time.Now().Before(held.expiry) {
		return held.value, nil
	}

	auth.tokenMu.Lock()
	defer auth.tokenMu.Unlock()

	// Re-checked: whoever held the mutex may already have exchanged one.
	if held := auth.token.Load(); held != nil && time.Now().Before(held.expiry) {
		return held.value, nil
	}

	token, lifetime, err := s.exchangeToken(ctx, auth)
	if err != nil {
		return "", err
	}
	auth.token.Store(&cachedToken{value: token, expiry: time.Now().Add(lifetime)})
	return token, nil
}

// cachedToken is a token and the moment it stops being trusted.
type cachedToken struct {
	value  string
	expiry time.Time
}

// forgetToken drops a held token, so the next call exchanges a fresh one.
//
// Called when the provider itself rejects the credential, which is the only
// authority on whether a token is still good: an expiry held here is a claim
// about the future -- read from expires_in, or estimated by an operator in
// tokenTtl -- and the provider can disagree with it at any time.
//
// A no-op for a scheme that holds nothing, so the caller does not have to ask
// which scheme it is.
func (s *Step) forgetToken(auth *authenticator) {
	if auth == nil {
		return
	}
	auth.token.Store(nil)
}

// tokenResponse is the part of an OAuth2 token response this step reads.
type tokenResponse struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
}

// exchangeToken obtains a token, by whichever exchange the scheme names.
//
// Every failure carries 502, because it is the exchange with the provider's
// issuer that failed. Unclassified they would surface as 500, telling a peer
// this adapter broke when it did not.
func (s *Step) exchangeToken(ctx context.Context, auth *authenticator) (string, time.Duration, error) {
	if auth.cfg.Scheme == util.AuthSchemeTokenQuery || auth.cfg.Scheme == util.AuthSchemeTokenHeader {
		return s.exchangeQueryToken(ctx, auth)
	}
	return s.exchangeOAuth2Token(ctx, auth)
}

// exchangeQueryToken POSTs a body of configured field names and reads the
// token out of a configured response field. The body is JSON, or form-encoded
// where the issuer wants that -- see AuthProfile.TokenEncoding.
//
// The lifetime is read from tokenExpiryField when the endpoint states one, and
// taken from tokenTtl when it does not -- see AuthProfile.
func (s *Step) exchangeQueryToken(ctx context.Context, auth *authenticator) (string, time.Duration, error) {
	cfg := auth.cfg
	secret := os.Getenv(cfg.TokenSecretEnv)
	user := ""
	if cfg.TokenUserEnv != "" {
		user = os.Getenv(cfg.TokenUserEnv)
	}
	if secret == "" || (cfg.TokenUserEnv != "" && user == "") {
		return "", 0, s.missingCredential(ctx, cfg.Provider, cfg.Scheme,
			strings.TrimPrefix(cfg.TokenUserEnv+" and "+cfg.TokenSecretEnv, " and "))
	}

	payload, contentType, err := tokenRequestBody(cfg, user, secret)
	if err != nil {
		return "", 0, s.permanentTokenErr(
			fmt.Errorf("token request body could not be built: %w", err))
	}

	body, err := s.postForToken(ctx, cfg, payload, contentType)
	if err != nil {
		return "", 0, err
	}

	// Decoded generically because the token's path is configured.
	var fields any
	if err := json.Unmarshal(body, &fields); err != nil {
		return "", 0, s.permanentTokenErr(fmt.Errorf("token response from %s is not JSON: %w",
			cfg.TokenURL, err))
	}
	tokens := ValuesAt(fields, cfg.TokenResponseField)
	if len(tokens) == 0 || tokens[0] == "" {
		return "", 0, s.permanentTokenErr(fmt.Errorf(
			"token response from %s carries no %s", cfg.TokenURL, cfg.TokenResponseField))
	}
	token := tokens[0]

	if cfg.TokenExpiryField != "" {
		lifetime, ok := expiryLifetime(fields, cfg.TokenExpiryField)
		if !ok {
			// Not cached for a guessed period, the same rule as oauth2.
			return "", 0, s.permanentTokenErr(fmt.Errorf(
				"token response from %s carries no future %s, so its lifetime is unknown",
				cfg.TokenURL, cfg.TokenExpiryField))
		}
		return token, lifetime, nil
	}

	// The skew is subtracted here for the same reason oauth2 subtracts it from
	// expires_in: a request that passed the expiry check must not arrive after
	// the token died. validate has already refused a ttl at or below it.
	return token, cfg.TokenTTL - util.TokenRefreshSkew, nil
}

// tokenRequestBody writes the login request in the issuer's encoding: the
// fixed body with the user and secret set at their (possibly dotted) fields,
// as JSON, or a flat form where the issuer wants that -- see
// AuthProfile.TokenEncoding.
//
// Both forms escape rather than concatenate, so a credential carrying a quote,
// a backslash or an ampersand cannot break out of the body it travels in.
func tokenRequestBody(cfg AuthProfile, user, secret string) ([]byte, string, error) {
	// Constants beside the credential: which KIND of caller this is, where the
	// issuer wants that said. validate has refused any that would overwrite
	// the user or the secret.
	if cfg.TokenEncoding == util.TokenEncodingForm {
		// A form carries no nesting, so the names are taken as written.
		form := url.Values{}
		if cfg.TokenUserField != "" {
			form.Set(cfg.TokenUserField, user)
		}
		form.Set(cfg.TokenSecretName, secret)
		for name, value := range cfg.TokenExtraFields {
			form.Set(name, value)
		}
		return []byte(form.Encode()), "application/x-www-form-urlencoded", nil
	}

	body := map[string]any{}
	if cfg.TokenRequestBody != "" {
		if err := json.Unmarshal([]byte(cfg.TokenRequestBody), &body); err != nil {
			return nil, "", fmt.Errorf("tokenRequestBody is not a JSON object: %w", err)
		}
	}
	if cfg.TokenUserField != "" {
		if err := setDottedField(body, cfg.TokenUserField, user); err != nil {
			return nil, "", err
		}
	}
	if err := setDottedField(body, cfg.TokenSecretName, secret); err != nil {
		return nil, "", err
	}
	for name, value := range cfg.TokenExtraFields {
		if err := setDottedField(body, name, value); err != nil {
			return nil, "", err
		}
	}
	// Marshalled rather than concatenated, for the same reason as the form.
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, "", err
	}
	return payload, "application/json", nil
}

// setDottedField sets a.b.c in a JSON object, creating the objects on the way.
func setDottedField(body map[string]any, path, value string) error {
	parts := strings.Split(path, ".")
	for _, part := range parts[:len(parts)-1] {
		next, exists := body[part]
		if !exists {
			child := map[string]any{}
			body[part] = child
			body = child
			continue
		}
		child, isObject := next.(map[string]any)
		if !isObject {
			return fmt.Errorf("token request field %q runs through %q, which is not an object", path, part)
		}
		body = child
	}
	body[parts[len(parts)-1]] = value
	return nil
}

// exchangeOAuth2Token performs the client_credentials grant.
func (s *Step) exchangeOAuth2Token(ctx context.Context, auth *authenticator) (string, time.Duration, error) {
	cfg := auth.cfg
	clientID, clientSecret := os.Getenv(cfg.ClientIDEnv), os.Getenv(cfg.ClientSecretEnv)
	if clientID == "" || clientSecret == "" {
		return "", 0, s.missingCredential(ctx, cfg.Provider, "oauth2",
			cfg.ClientIDEnv+" and "+cfg.ClientSecretEnv)
	}

	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {clientID},
		"client_secret": {clientSecret},
	}
	body, err := s.postForToken(ctx, cfg, []byte(form.Encode()),
		"application/x-www-form-urlencoded")
	if err != nil {
		return "", 0, err
	}

	var parsed tokenResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", 0, s.permanentTokenErr(fmt.Errorf("token response from %s is not JSON: %w",
			cfg.TokenURL, err))
	}
	if parsed.AccessToken == "" {
		return "", 0, s.permanentTokenErr(
			fmt.Errorf("token response from %s carries no access_token", cfg.TokenURL))
	}
	lifetime, ok := tokenLifetime(parsed.ExpiresIn, util.TokenRefreshSkew)
	if !ok {
		return "", 0, s.permanentTokenErr(fmt.Errorf(
			"token response from %s carries no usable expires_in, so its lifetime is unknown",
			cfg.TokenURL))
	}
	return parsed.AccessToken, lifetime, nil
}

// postForToken sends the exchange and returns the body of a 2xx, classifying
// every failure the same way for both schemes.
//
// Shared deliberately: the retry decision is the interesting part -- an
// unreachable endpoint, an unreadable response, a 5xx and a 429 are worth
// another attempt, and a 4xx is configuration that will fail identically next
// time. Two copies of that would drift.
func (s *Step) postForToken(ctx context.Context, cfg AuthProfile, payload []byte,
	contentType string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.TokenURL,
		strings.NewReader(string(payload)))
	if err != nil {
		// A tokenUrl that will not parse is configuration.
		return nil, s.permanentTokenErr(
			fmt.Errorf("token request could not be built: %w", err))
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", util.UserAgent)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, s.tokenErr(fmt.Errorf("token endpoint %s could not be reached: %w",
			cfg.TokenURL, err))
	}
	defer resp.Body.Close()

	// Bounded like any other upstream read.
	body, err := io.ReadAll(io.LimitReader(resp.Body, s.config.MaxResponseBytes+1))
	if err != nil {
		return nil, s.tokenErr(fmt.Errorf("token response could not be read: %w", err))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// The status, not the body: a failure body routinely quotes the
		// request back.
		log.Warnf(ctx, "token endpoint %s returned %s: %s",
			cfg.TokenURL, resp.Status, s.explainRedacted(body))
		err := fmt.Errorf("token endpoint returned %s", resp.Status)
		// The same rule the provider's own status gets: 5xx and 429 ask to be
		// tried again, and every other 4xx is a statement about the request --
		// here, usually that the credentials are wrong.
		if resp.StatusCode < http.StatusInternalServerError &&
			resp.StatusCode != http.StatusTooManyRequests {
			return nil, s.permanentTokenErr(err)
		}
		return nil, s.tokenErr(err)
	}
	return body, nil
}

// tokenErr classifies a failed exchange. Always 502: the failure is the
// issuer's, never the caller's.
//
// Retryable unless the caller says otherwise. The exchange is network I/O to a
// third party, so the same 5xx and 429 that earn a retry against the provider
// earn one here; permanent causes are marked with permanentTokenErr instead.
func (s *Step) tokenErr(err error) error {
	return model.NewCodedErr(http.StatusBadGateway, util.CodeUpstreamUnavailable,
		fmt.Errorf("oauth2 token exchange failed: %w", err))
}

// permanentTokenErr is tokenErr for a cause no further attempt would change: a
// token URL that cannot be built, a 4xx that is not 429, or a response the
// issuer will keep sending in the same shape.
func (s *Step) permanentTokenErr(err error) error {
	return util.DoNotRetry(s.tokenErr(err))
}

// expiryLifetime reads an expiry stated as Unix seconds or an RFC 3339 time and
// returns how long the token may be held, false when it is absent, unreadable,
// or already past.
func expiryLifetime(fields any, path string) (time.Duration, bool) {
	leaves := LeavesAt(fields, path)
	if len(leaves) == 0 {
		return 0, false
	}
	var expiry time.Time
	switch value := leaves[0].(type) {
	case float64:
		expiry = time.Unix(int64(value), 0)
	case string:
		parsed, err := time.Parse(time.RFC3339, value)
		if err != nil {
			return 0, false
		}
		expiry = parsed
	default:
		return 0, false
	}
	return tokenLifetime(int(time.Until(expiry)/time.Second), util.TokenRefreshSkew)
}

// tokenLifetime turns expires_in into how long the token may be held, or
// reports that it may not be held at all.
//
// Read from the response, never from config: the issuer owns this number, and a
// configured copy is wrong the moment a realm is retuned -- silently, with
// every request 401ing.
//
// skew is subtracted so a request that passed the check cannot arrive after
// expiry. The false return says "we were not told", which is not a lifetime:
// no expires_in is refused rather than cached for a guessed period.
func tokenLifetime(expiresIn int, skew time.Duration) (time.Duration, bool) {
	if expiresIn <= 0 {
		return 0, false
	}
	lifetime := time.Duration(expiresIn) * time.Second
	// A lifetime at or under the skew would put the expiry in the past, making
	// every request fetch a fresh token. Half is still early enough.
	if lifetime <= skew {
		return lifetime / 2, true
	}
	return lifetime - skew, true
}
