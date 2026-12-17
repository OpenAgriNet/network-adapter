// Package common serves a Beckn capability by calling an ordinary API that has
// never heard of Beckn: recognise the capability, resolve the call plan,
// translate out, call, translate back.
//
// Common to the three capability plugins and to nothing else. Each of them --
// WeatherObservation, MandiPrice, KnowledgeAdvisory -- is a name, a set of
// binding keys and a credential profile over this machinery. Something shared
// by fewer than all three belongs in its own package, not here on the strength
// of the name.
//
// Nothing about any provider or domain is held here. What varies per capability
// comes from the registry (endpoint, method, budget, which mapping) and from
// the mapping itself. "Upstream" is the registry's word for the API being
// called, and stays the word for it throughout.
package common

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/beckn-one/beckn-onix/pkg/log"
	"github.com/beckn-one/beckn-onix/pkg/model"
	"github.com/beckn-one/beckn-onix/pkg/plugin/definition"
	"github.com/beckn-one/beckn-onix/pkg/plugin/implementation/internal/common/util"
)

// Prerequisites are the values a capability needs that its payload does not
// carry, keyed by binding key.
//
// A mapping cannot produce them: a station id comes from a spatial lookup, a
// market code from a table. That is real I/O, and no expression language should
// do it. What a function returns reaches the mapping as _local, so the mapping
// still decides what the provider is asked for. Most capabilities need none.
type Prerequisites map[string]func(context.Context, any) (map[string]any, error)

// Envelope seals a provider's request once, before the retry loop, and
// returns the opener for its answer (ADR-0001).
type Envelope interface {
	Seal(ctx context.Context, exchange Exchange, mapped []byte) (sealed []byte, open Opener, err error)
}

// Opener decrypts the answer to one sealed request.
type Opener func(ctx context.Context, answer []byte) ([]byte, error)

// Exchange is the call an envelope wraps: action, Beckn payload and call plan,
// and the registry, for an envelope that calls another participant too.
type Exchange struct {
	Action   string
	Beckn    any
	Plan     *model.ProviderRecord
	Registry definition.ProviderRecordLookup
}

// Config holds configuration parameters for the step.
type Config struct {
	// The capabilities this step answers to. A request for anything else
	// passes through untouched.
	//
	// A list because a provider can serve several, and a second config entry
	// with the same plugin id would collide in the handler's step map -- losing
	// a capability with no error anywhere. What differs per capability comes
	// from the registry, so one step serving several needs nothing more.
	BindingKeys []string `yaml:"bindingKeys" json:"bindingKeys"`

	// Override where the two halves of a binding key sit in a payload. Absent
	// means the Beckn v2 convention, which every deployment should use.
	//
	// A network convention, not a preference: every participant must agree or
	// requests silently fail to match. Configurable only so a spec change can
	// be tracked without waiting for a release. Both or neither.
	//
	// Either may list several comma-separated paths, paired by position and
	// tried in order until one finds a binding.
	ProviderIDAt     string `yaml:"providerIdAt" json:"providerIdAt"`
	CapabilityCodeAt string `yaml:"capabilityCodeAt" json:"capabilityCodeAt"`

	// Envelopes, keyed by binding key, or by participant id for all of that
	// provider's bindings. Unlisted bindings get plain JSON. Built by the
	// domain package.
	Envelopes map[string]Envelope `yaml:"-" json:"-"`

	// HostedElsewhere: binding key or participant id -> action -> binding key
	// whose host serves it (ADR-0002).
	HostedElsewhere map[string]map[string]string `yaml:"-" json:"-"`

	// CredentialFrom: binding key -> action -> binding key whose credential
	// that action sends. The mirror of HostedElsewhere: that one swaps the
	// host and keeps the credential, this one swaps the credential and keeps
	// the host. For a provider whose actions, not capabilities, sit behind
	// different logins.
	CredentialFrom map[string]map[string]string `yaml:"-" json:"-"`

	// One credential profile per provider, keyed by participant id -- the left
	// half of a binding key.
	//
	// Per provider because a step serves several binding keys and the providers
	// behind them need not authenticate alike: one may take oauth2 client
	// credentials, the next a token in a query parameter. Everything else that
	// differs per provider already comes from the registry, so auth was the one
	// thing pinned to the step.
	//
	// NO step-wide default: a missing profile is refused at startup rather than
	// quietly falling through to sending nothing.
	//
	// Built by ParseProviderAuth, not decoded from YAML -- an operator writes a
	// nested block per provider, which pkg/plugin flattens on the way in.
	AuthByProvider map[string]*AuthProfile `yaml:"-" json:"-"`

	// MaxResponseBytes caps what is read from the provider.
	MaxResponseBytes int64 `yaml:"maxResponseBytes" json:"maxResponseBytes"`

	// SessionByBinding is the session settings per binding key, for a provider
	// that hands out a token on one call and expects it back on the next.
	//
	// Built by ParseProviderSessions, not decoded from YAML, for the same
	// reason AuthByProvider is.
	SessionByBinding map[string]*SessionProfile `yaml:"-" json:"-"`
}

// Step serves whatever capabilities a domain package configures it for. It is
// safe for concurrent use.
type Step struct {
	config        *Config
	paths         []Paths
	prerequisites Prerequisites
	registry      definition.ProviderRecordLookup
	networks      admittedLookup
	mapper        definition.Mapper
	httpClient    *http.Client

	// One per provider, built at startup so a request only looks one up. Each
	// holds its own token, so two oauth2 providers cannot share one.
	auth map[string]*authenticator

	// The deployment's shared store, where a per-farmer session is held
	// between the call that buys it and the calls that spend it. Nil when the
	// deployment configures no cache plugin, which a session binding refuses
	// at startup rather than on the first request.
	cache definition.Cache
}

// admittedLookup lists the networks this one admitted. Narrowed from the
// registry, so a plugin needs no dependency only the federated path uses.
type admittedLookup interface {
	AdmittedNetworks(ctx context.Context) ([]model.AdmittedNetwork, error)
}

// New creates the step.
func New(ctx context.Context, cache definition.Cache, registry definition.ProviderRecordLookup,
	mapper definition.Mapper, prerequisites Prerequisites, cfg *Config) (*Step, func() error, error) {
	if registry == nil {
		return nil, nil, errors.New("a provider record lookup is required")
	}
	if mapper == nil {
		return nil, nil, errors.New("a mapper is required")
	}
	if cfg == nil {
		cfg = &Config{}
	}
	if err := applyDefaults(cfg); err != nil {
		return nil, nil, err
	}

	pathList, err := bindingPathList(cfg)
	if err != nil {
		return nil, nil, err
	}

	step := &Step{
		config:        cfg,
		paths:         pathList,
		prerequisites: prerequisites,
		registry:      registry,
		mapper:        mapper,
		// The timeout is per request, from the registry's budget.
		httpClient: &http.Client{CheckRedirect: util.RefuseOffHostRedirect},
		auth:       make(map[string]*authenticator, len(cfg.AuthByProvider)),
		cache:      cache,
	}

	// A session needs somewhere to live. Refused here, because a deployment
	// that configured the binding and forgot the cache plugin would otherwise
	// look healthy until the first farmer verified an OTP.
	if len(cfg.SessionByBinding) > 0 && cache == nil {
		return nil, nil, fmt.Errorf(
			"%s configures a session and the deployment has no cache plugin to hold it",
			strings.Join(sessionBindings(cfg), ", "))
	}
	// Absent is a deployment that federates with nobody. Only a request
	// addressed elsewhere needs it, and that path refuses rather than guessing.
	if networks, ok := registry.(admittedLookup); ok {
		step.networks = networks
	}

	for provider, profile := range cfg.AuthByProvider {
		step.auth[provider] = &authenticator{cfg: *profile}
	}

	closer := func() error {
		log.Debugf(ctx, "Cleaning up upstream step resources")
		step.httpClient.CloseIdleConnections()
		return nil
	}

	log.Infof(ctx, "Upstream step created for %s", strings.Join(cfg.BindingKeys, ", "))
	return step, closer, nil
}

// ParseStepConfig reads the flat map a deployment writes into a typed Config.
// Defaults and validation stay in the domain package's New, which is the one
// place that knows what the capability needs.
//
// EXPORTED for the cmd package that builds a plugin. Every provider step reads
// the same four settings the same way, and a copy per plugin is one more place
// for a key name to be misspelled with nothing to catch it.
func ParseStepConfig(config map[string]string) (*Config, error) {
	cfg := &Config{
		BindingKeys:      splitList(config["bindingKeys"]),
		ProviderIDAt:     config["providerIdAt"],
		CapabilityCodeAt: config["capabilityCodeAt"],
	}

	if raw := config["maxResponseBytes"]; raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid maxResponseBytes value '%s': %w", raw, err)
		}
		if value <= 0 {
			return nil, fmt.Errorf("maxResponseBytes must be positive, got %d", value)
		}
		cfg.MaxResponseBytes = value
	}

	// Sessions first, and auth reads what is left: ParseProviderAuth refuses
	// every dashed setting it does not recognise, which is what catches a
	// misspelled credential, so a session setting has to be gone by then.
	sessions, rest, err := ParseProviderSessions(config)
	if err != nil {
		return nil, err
	}
	cfg.SessionByBinding = sessions

	// Before auth, for the same reason sessions are: ParseProviderAuth refuses
	// every dashed setting it does not recognise.
	overrides, rest, err := ParseCredentialOverrides(rest)
	if err != nil {
		return nil, err
	}
	cfg.CredentialFrom = overrides

	// One credential profile per provider.
	auth, err := ParseProviderAuth(rest)
	if err != nil {
		return nil, err
	}
	cfg.AuthByProvider = auth

	return cfg, nil
}

// splitList reads a comma-separated config value, trimming spaces and dropping
// blanks.
func splitList(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// BindingPaths resolves where this step reads a binding key from.
//
// Both halves or neither: one overridden and one defaulted would match nothing,
// silently, on every request.
//
// EXPORTED for a domain package that has to answer "is this payload mine?" the
// same way this step does -- AgricultureFacility, whose search.go fans one
// request out over several capability types. The alternative is reading the
// same two config fields a second time, which is how the two drift apart.
//
// A path list is refused: such a caller reads only one pair.
func BindingPaths(cfg *Config) (Paths, error) {
	pathList, err := bindingPathList(cfg)
	if err != nil {
		return Paths{}, err
	}
	if len(pathList) > 1 {
		return Paths{}, errors.New("providerIdAt and capabilityCodeAt list several paths, which only the step itself reads")
	}
	return pathList[0], nil
}

// bindingPathList returns the path pairs to try, in order: the comma-separated
// halves paired by position.
func bindingPathList(cfg *Config) ([]Paths, error) {
	if cfg.ProviderIDAt == "" && cfg.CapabilityCodeAt == "" {
		return []Paths{BecknV2}, nil
	}
	if cfg.ProviderIDAt == "" {
		return nil, errors.New("capabilityCodeAt is set without providerIdAt")
	}
	if cfg.CapabilityCodeAt == "" {
		return nil, errors.New("providerIdAt is set without capabilityCodeAt")
	}
	providers := strings.Split(cfg.ProviderIDAt, ",")
	capabilities := strings.Split(cfg.CapabilityCodeAt, ",")
	if len(providers) != len(capabilities) {
		return nil, fmt.Errorf("providerIdAt lists %d paths and capabilityCodeAt %d; they pair by position",
			len(providers), len(capabilities))
	}
	pairs := make([]Paths, len(providers))
	for i := range providers {
		pairs[i] = Paths{ProviderID: strings.TrimSpace(providers[i]), CapabilityCode: strings.TrimSpace(capabilities[i])}
		if err := pairs[i].Validate(); err != nil {
			return nil, err
		}
	}
	return pairs, nil
}

// applyDefaults fills in what was left out and rejects what cannot be defaulted.
func applyDefaults(cfg *Config) error {
	// No default: this package serves whatever a domain package points it at,
	// so any default would name one provider's capability and be silently
	// wrong for every other.
	if len(cfg.BindingKeys) == 0 {
		return errors.New("bindingKeys is required: it is what this step answers to")
	}
	for _, key := range cfg.BindingKeys {
		if strings.TrimSpace(key) == "" {
			return errors.New("bindingKeys carries an empty entry")
		}
	}
	if cfg.MaxResponseBytes <= 0 {
		cfg.MaxResponseBytes = util.DefaultMaxResponseBytes
	}
	if cfg.AuthByProvider == nil {
		cfg.AuthByProvider = map[string]*AuthProfile{}
	}

	// Both directions, because each catches a different silent mistake: a
	// profile for an unserved provider is a typo applying to nothing, and a
	// served provider with no profile would send no credential at all.
	//
	// A profile may be named for a provider or for one of its bindings.
	// See docs/adr/0006-a-binding-may-carry-its-own-credential.md
	served := map[string]bool{}
	for _, key := range cfg.BindingKeys {
		served[providerIDFrom(key)] = true
		served[key] = true
	}
	for name := range cfg.AuthByProvider {
		if !served[name] {
			return fmt.Errorf(
				"auth is configured for %q, which is not a provider or binding in bindingKeys (%s)",
				name, strings.Join(cfg.BindingKeys, ", "))
		}
	}
	for _, key := range cfg.BindingKeys {
		// Named for the binding, else for its provider -- the same order
		// authenticate resolves in, so startup checks what will be sent.
		name := key
		profile, ok := cfg.AuthByProvider[name]
		if !ok {
			name = providerIDFrom(key)
			profile, ok = cfg.AuthByProvider[name]
		}
		if !ok {
			return fmt.Errorf(
				"%q is served but has no auth block; every provider declares its own, "+
					"using authScheme none where the upstream needs no credential", key)
		}
		profile.Provider = name
		if err := profile.validate(); err != nil {
			return err
		}
	}

	// An envelope or host for an unserved provider or binding is a typo.
	for key := range cfg.Envelopes {
		if !served[key] {
			return fmt.Errorf(
				"an envelope is configured for %q, which is not a provider or binding in bindingKeys (%s)",
				key, strings.Join(cfg.BindingKeys, ", "))
		}
	}
	for key := range cfg.HostedElsewhere {
		if !served[key] {
			return fmt.Errorf(
				"an action host is configured for %q, which is not a provider or binding in bindingKeys (%s)",
				key, strings.Join(cfg.BindingKeys, ", "))
		}
	}
	// Both the binding that borrows and the one lent from: a typo in either
	// silently sends the wrong credential, which reads as the provider
	// refusing the farmer.
	for key, byAction := range cfg.CredentialFrom {
		if !served[key] {
			return fmt.Errorf(
				"credentialFrom is configured for %q, which is not a provider or binding in bindingKeys (%s)",
				key, strings.Join(cfg.BindingKeys, ", "))
		}
		for action, from := range byAction {
			if _, ok := cfg.AuthByProvider[from]; !ok {
				return fmt.Errorf(
					"credentialFrom %s=%s names %q, which has no credential profile",
					action, from, from)
			}
		}
	}
	for _, key := range sortedKeys(cfg.SessionByBinding) {
		if !served[key] {
			return fmt.Errorf(
				"a session is configured for %q, which is not a provider or binding in bindingKeys (%s)",
				key, strings.Join(cfg.BindingKeys, ", "))
		}
	}
	return nil
}
