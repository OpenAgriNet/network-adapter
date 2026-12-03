package Grievance

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/beckn-one/beckn-onix/pkg/log"
	"github.com/beckn-one/beckn-onix/pkg/plugin/implementation/internal/common"
	"github.com/beckn-one/beckn-onix/pkg/plugin/implementation/internal/common/envelope"
)

// followUpFields are a provider block's follow-up settings, read here and not
// by envelope.Parse.
var followUpFields = map[string]func(*followUpSettings, string){
	"followUpPath":      func(s *followUpSettings, v string) { s.path = v },
	"followUpField":     func(s *followUpSettings, v string) { s.field = v },
	"followUpActions":   func(s *followUpSettings, v string) { s.actions = v },
	"followUpTimeoutMs": func(s *followUpSettings, v string) { s.timeoutMs = v },
	"followUpMethod":    func(s *followUpSettings, v string) { s.method = v },
	"followUpQuery":     func(s *followUpSettings, v string) { s.query = v },
	"followUpWhen":      func(s *followUpSettings, v string) { s.when = v },
}

type followUpSettings struct{ path, field, actions, timeoutMs, method, query, when string }

// followUp makes a second read after a successful call on the provider's own
// host and adds its answer under field; on failure the field is absent, never
// empty (ADR-0005). PM-KISAN application status reads its blockers this way.
type followUp struct {
	inner      common.Envelope
	unverified envelope.UnverifiedSealer
	provider   string
	path       string
	field      string
	actions    map[string]bool
	timeoutMs  int
	client     *http.Client

	// A GET follow-up reads a value the first call did not return, from a
	// path the provider keys by query parameter rather than by body. PMFBY's
	// farmerMobileExists is the case: verifyMobile answers only
	// {"verified": true}, and every policy and claim read needs the farmerID
	// that call alone can produce. See
	// bharat-provider-backend/docs/PMFBY_FLOW.md, where v1 does the same.
	method string
	// name=source pairs. A source is env:NAME for a credential, or a dotted
	// path into the Beckn payload. Credentials are read here and never
	// written to config, the registry or a log.
	query []queryParam
	// path=value on the plain first answer, and the follow-up is skipped
	// unless it holds. A GET follow-up has no pmkisanSaidYes to fall back on.
	whenPath, whenValue string
}

// queryParam is one name=source pair from followUpQuery.
type queryParam struct{ name, source string }

var _ common.Envelope = (*followUp)(nil)

// splitFollowUps takes the follow-up settings out of the plugin config.
func splitFollowUps(config map[string]string) (map[string]*followUpSettings, map[string]string) {
	settings := map[string]*followUpSettings{}
	rest := make(map[string]string, len(config))
	for key, value := range config {
		field, provider, dashed := strings.Cut(key, "-")
		set, isFollowUp := followUpFields[field]
		if !dashed || !isFollowUp {
			rest[key] = value
			continue
		}
		if settings[provider] == nil {
			settings[provider] = &followUpSettings{}
		}
		set(settings[provider], value)
	}
	return settings, rest
}

// newFollowUp wraps a provider's envelope with its follow-up read.
func newFollowUp(provider string, s followUpSettings, inner common.Envelope) (*followUp, error) {
	actions := map[string]bool{}
	for _, a := range strings.Split(s.actions, ",") {
		if a = strings.TrimSpace(a); a != "" {
			actions[a] = true
		}
	}
	if s.path == "" || s.field == "" || len(actions) == 0 {
		return nil, fmt.Errorf("%s: followUpPath, followUpField and followUpActions are set together or not at all", provider)
	}
	method := strings.ToUpper(strings.TrimSpace(s.method))
	if method == "" {
		method = http.MethodPost
	}
	if method != http.MethodPost && method != http.MethodGet {
		return nil, fmt.Errorf("%s: followUpMethod must be POST or GET, got %q", provider, s.method)
	}

	// A POST follow-up re-sends the sealed body, so it needs the envelope. A
	// GET one sends no body at all and asks for a provider whose answer is
	// plain, so it does not.
	var unverified envelope.UnverifiedSealer
	if method == http.MethodPost {
		sealer, ok := inner.(envelope.UnverifiedSealer)
		if inner == nil || !ok {
			return nil, fmt.Errorf("%s: a follow-up needs the provider's envelope to seal it", provider)
		}
		unverified = sealer
	}

	var query []queryParam
	for _, pair := range strings.Split(s.query, ",") {
		if pair = strings.TrimSpace(pair); pair == "" {
			continue
		}
		name, source, found := strings.Cut(pair, "=")
		name, source = strings.TrimSpace(name), strings.TrimSpace(source)
		if !found || name == "" || source == "" {
			return nil, fmt.Errorf("%s: followUpQuery %q must be name=source pairs separated by commas", provider, s.query)
		}
		query = append(query, queryParam{name: name, source: source})
	}
	if method == http.MethodGet && len(query) == 0 {
		return nil, fmt.Errorf("%s: a GET follow-up needs followUpQuery to say what to ask for", provider)
	}

	var whenPath, whenValue string
	if raw := strings.TrimSpace(s.when); raw != "" {
		path, value, found := strings.Cut(raw, "=")
		whenPath, whenValue = strings.TrimSpace(path), strings.TrimSpace(value)
		if !found || whenPath == "" || whenValue == "" {
			return nil, fmt.Errorf("%s: followUpWhen %q must be path=value", provider, s.when)
		}
	}
	if method == http.MethodGet && whenPath == "" {
		return nil, fmt.Errorf("%s: a GET follow-up needs followUpWhen, so a refused first call does not fetch anything", provider)
	}
	timeoutMs := 0
	if strings.TrimSpace(s.timeoutMs) != "" {
		ms, err := strconv.Atoi(strings.TrimSpace(s.timeoutMs))
		if err != nil || ms <= 0 {
			return nil, fmt.Errorf("%s: followUpTimeoutMs must be a positive number of milliseconds, got %q", provider, s.timeoutMs)
		}
		timeoutMs = ms
	}
	return &followUp{inner: inner, unverified: unverified, provider: provider, path: s.path, field: s.field,
		actions: actions, timeoutMs: timeoutMs, client: envelope.NewClient(),
		method: method, query: query, whenPath: whenPath, whenValue: whenValue}, nil
}

// Seal seals through the provider's envelope and, for a follow-up action,
// wraps the opener so a successful answer gets the second read added.
func (f *followUp) Seal(ctx context.Context, exchange common.Exchange, mapped []byte) ([]byte, common.Opener, error) {
	// A provider may have a follow-up and no envelope: PMFBY sends plain JSON
	// and still needs a second read. Then there is nothing to seal and the
	// answer is already plain, so stand in for the envelope that is not there.
	sealed, open, err := mapped, common.Opener(func(_ context.Context, answer []byte) ([]byte, error) {
		return answer, nil
	}), error(nil)
	if f.inner != nil {
		sealed, open, err = f.inner.Seal(ctx, exchange, mapped)
	}
	if err != nil || !f.actions[exchange.Action] {
		return sealed, open, err
	}
	return sealed, func(ctx context.Context, answer []byte) ([]byte, error) {
		plain, err := open(ctx, answer)
		if err != nil || !f.shouldFollow(plain) {
			return plain, err
		}
		extra, ok := f.read(ctx, exchange, mapped)
		if !ok {
			return plain, nil
		}
		var first map[string]any
		if json.Unmarshal(plain, &first) != nil {
			return plain, nil
		}
		// Said once per follow-up, because a successful one was otherwise
		// silent: an answer that is missing the value reads the same whether
		// the call was made and had nothing to give, or was never made at
		// all. The value itself is not logged -- it identifies a farmer.
		log.Debugf(ctx, "%s's follow-up %s answered, added under %s",
			f.provider, f.path, f.field)
		first[f.field] = extra
		return json.Marshal(first)
	}, nil
}

// read makes the follow-up call. A failure is logged, never returned.
func (f *followUp) read(ctx context.Context, exchange common.Exchange, mapped []byte) (any, bool) {
	if exchange.Plan == nil || exchange.Plan.BaseURL == "" {
		return nil, false
	}
	var plain []byte
	if f.method == http.MethodGet {
		raw, err := f.get(ctx, exchange)
		if err != nil {
			log.Warnf(ctx, "%s's follow-up %s was not read: %v", f.provider, f.path, err)
			return nil, false
		}
		plain = raw
	} else {
		sealed, open, err := f.unverified.SealWithoutVerify(ctx, exchange, mapped)
		if err != nil {
			log.Warnf(ctx, "%s's follow-up %s was not sent: %v", f.provider, f.path, err)
			return nil, false
		}
		answer, err := envelope.Post(ctx, f.client, f.provider, "the follow-up read", exchange.Plan.BaseURL, f.path, f.timeoutMs, sealed)
		if err != nil {
			return nil, false
		}
		plain, err = open(ctx, answer)
		if err != nil {
			log.Warnf(ctx, "%s's follow-up %s answered with nothing usable", f.provider, f.path)
			return nil, false
		}
	}
	var extra any
	if json.Unmarshal(plain, &extra) != nil {
		return nil, false
	}
	return extra, true
}

// shouldFollow decides whether the first answer earned the second call.
//
// followUpWhen is the general rule: a path and the value it must hold on the
// plain first answer. Without it the PM-KISAN flag is the test, which is what
// the POST follow-ups were written against and still read.
func (f *followUp) shouldFollow(plain []byte) bool {
	if f.whenPath == "" {
		return pmkisanSaidYes(plain)
	}
	var answer any
	if json.Unmarshal(plain, &answer) != nil {
		return false
	}
	return strings.EqualFold(textOf(dig(answer, f.whenPath)), f.whenValue)
}

// get makes the follow-up as a GET with a query string, for a provider that
// keys this read by parameter rather than by body. Nothing is sealed: the
// request carries no body, and a provider wanting one would not be configured
// this way.
func (f *followUp) get(ctx context.Context, exchange common.Exchange) ([]byte, error) {
	values := url.Values{}
	for _, p := range f.query {
		value := ""
		if name, isEnv := strings.CutPrefix(p.source, "env:"); isEnv {
			value = os.Getenv(name)
			if value == "" {
				// Named, never printed: the variable is the operator's to
				// provide and what it holds is a credential.
				return nil, fmt.Errorf("%s is not configured", name)
			}
		} else {
			value = textOf(dig(exchange.Beckn, p.source))
			if value == "" {
				return nil, fmt.Errorf("%s is empty in the request", p.source)
			}
		}
		values.Set(p.name, value)
	}

	timeout := f.timeoutMs
	if timeout <= 0 {
		timeout = 10000
	}
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Millisecond)
	defer cancel()

	target := strings.TrimRight(exchange.Plan.BaseURL, "/") + f.path + "?" + values.Encode()
	request, err := http.NewRequestWithContext(callCtx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	response, err := f.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		// The query string carries a credential, so the URL never reaches a log.
		return nil, fmt.Errorf("%s answered %s", f.path, response.Status)
	}
	return body, nil
}

// dig reads a.b.c and a.b[0].c out of a parsed JSON value.
func dig(node any, path string) any {
	for _, step := range strings.Split(path, ".") {
		name, rest, _ := strings.Cut(step, "[")
		if name != "" {
			object, ok := node.(map[string]any)
			if !ok {
				return nil
			}
			node = object[name]
		}
		for rest != "" {
			index, more, _ := strings.Cut(rest, "]")
			rest = strings.TrimPrefix(more, "[")
			list, ok := node.([]any)
			if !ok {
				return nil
			}
			at, err := strconv.Atoi(index)
			if err != nil || at < 0 || at >= len(list) {
				return nil
			}
			node = list[at]
		}
	}
	return node
}

// textOf renders a JSON scalar as text.
//
// trimmedString, which the PM-KISAN flag uses, reads strings only -- and that
// is right for it, because PM-KISAN answers "True" quoted. PMFBY answers
// {"verified": true} as a JSON boolean, which would come back empty from that
// and leave followUpWhen never matching: the follow-up would silently never
// fire and the farmerID would never be fetched.
func textOf(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case bool:
		return strconv.FormatBool(typed)
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	default:
		return ""
	}
}
