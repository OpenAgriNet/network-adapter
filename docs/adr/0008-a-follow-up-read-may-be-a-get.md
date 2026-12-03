# ADR-0008 — A follow-up read may be a GET keyed by query parameter

**Status:** Accepted
**Date:** 2026-12-03

## Context

A follow-up makes a second read after a successful call and adds its answer
under a field, so a mapping can use both. It was written for PM-KISAN
application status, which chains `/ChatbotBeneficiaryStatus` onto its status
call: a POST of the same sealed body, to a provider whose answers are
enveloped.

PMFBY policy and claim status needs the same shape and none of those
properties. `verifyMobile` proves the farmer owns the mobile and answers
`{"status":true,"data":{"verified":true}}` — no identifier. Both reads take a
`farmerID`, a 36-character GUID the farmer has never seen and which only
`farmerMobileExists` can produce from a mobile number. v1 makes exactly this
call on every read; see `bharat-provider-backend/docs/PMFBY_FLOW.md`.

That call is a GET whose parameters carry the mobile and a credential of its
own — `authToken` in the query string, not a header, which is a third
authentication style on a provider that already has two. PMFBY sends plain
JSON, so there is no envelope to seal with or open through.

The Beckn protocol offers no action that means "look up this farmer's
identifier", and adding one is a network-wide contract change to describe one
provider's indirection.

## Decision

A follow-up may set `followUpMethod: GET`. Then:

`followUpQuery` says what to ask with, as `name=source` pairs. A source is
either a dotted path into the Beckn payload or `env:NAME` for a credential,
read at call time and never written to config, the registry or a log — the
query string holds it, so the URL is never logged either.

`followUpWhen` gates it, as `path=value` on the plain first answer. A GET
follow-up has no `pmkisanSaidYes` to fall back on, and without a gate a
refused OTP would fetch a farmer's identifier.

A GET follow-up needs no envelope. The POST ones still require one, and a
provider with a follow-up and no envelope no longer panics at startup.

Nothing changes for a follow-up that sets none of these: no `followUpMethod`
is POST, and no `followUpWhen` is the PM-KISAN flag.

## Alternatives considered

**Add a Beckn action for the lookup.** The protocol allows ten and none fits;
inventing one makes every peer carry a verb that exists for one provider.

**Hold the identifier in the adapter session instead.** It is not a session —
it is a parameter the reads take, and v1 refetches it per read rather than
storing it. Holding it would also need the adapter to write into a body it has
already sealed.

**Let the tool make the call.** Moves a provider's indirection into one client,
and leaves the adapter's session gate with nothing to hold.

## Consequences

A follow-up is now two shapes rather than one, and which applies is decided by
a setting rather than by the provider. The POST path is unchanged and still the
default, so the cost falls on whoever configures the new one.

`followUpWhen` compares text, so a provider answering a JSON boolean or number
is rendered before comparison. `trimmedString`, which the PM-KISAN flag uses,
reads strings only and is deliberately left alone: PM-KISAN answers `"True"`
quoted, and widening it would change a gate that works.

A credential can now reach a provider in a query string. That is the provider's
choice, not ours, but it means a URL in this path must never be logged, and the
code does not log it.
