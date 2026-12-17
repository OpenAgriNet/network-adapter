# ADR-0007 — A capability may send a different credential per action

**Status:** Accepted
**Date:** 2026-12-03

## Context

ADR-0006 keyed a credential profile by binding, so one participant could hold
two logins — one per capability. PMFBY needs a third thing: two logins inside
*one* capability.

Its grievance capability spans both of PMFBY's systems. `init` and `confirm`
send and verify an OTP, which are NIC endpoints under
`/api/v1/services/nic/*`. `support` and `status` file and read the grievance,
which are FGMS endpoints under `/krphapi/FGMS/*`. The two take different
logins, and NIC answers `403 unauthorised request` to the FGMS one.

Configured as FGMS, a farmer could read a ticket they already held and could
never file one: every OTP call was refused before it reached a farmer-visible
step. Configured as NIC, filing and reading would break instead. One capability,
and no way to say that two of its four actions authenticate differently.

`HostedElsewhere` (ADR-0002) looks like the answer and is not. It swaps the
*host* for an action and deliberately keeps the originating credential, which
is the opposite of what is needed here.

PMFBY's tool docstring already forbade using the wrong system and named the
right one. It made no difference, which is the second time on this provider
that documentation lost to configuration.

## Decision

A binding may name, per action, the binding whose credential that action sends:

    credentialFrom-pmfby|openagrinet:Grievance: "init=pmfby|openagrinet:SchemeApplication,confirm=..."

Resolution happens where the credential is chosen, before the request is built.
Only the credential moves — the host, the session, the envelope and the mapping
all remain the borrowing binding's.

It is the mirror of `HostedElsewhere`: that one swaps the host and keeps the
credential; this one swaps the credential and keeps the host. Both are keyed
binding → action → binding, and both fall back to the binding's own.

A lender with no credential profile is refused at startup. The alternative is
sending the wrong credential silently, which a farmer sees as the provider
refusing them.

## Alternatives considered

**Split the capability in two.** Grievance would become two capabilities so
each could hold one login. That changes the network contract — the catalog,
the registry rows and every caller — to describe an implementation detail of
one provider.

**Let `HostedElsewhere` carry the credential too.** It would conflate two
independent questions and silently change the four providers already using it.

**Give the tool both credentials and let it choose.** Moves an authentication
rule out of the adapter, where it is enforced for every caller, into one
client. A second client would have to reimplement it.

## Consequences

A capability no longer authenticates as exactly one thing. Reading a config now
means checking whether an action borrows, and the borrowed profile may itself
be inherited from a participant — two hops rather than one.

Nothing changes for a binding that does not set it, and nothing in this
repository sets it: the key is absent from every provider template except
PMFBY's grievance block.

The rule that an action's credential and its host are chosen independently is
now explicit in both directions, which it was not when only the host could move.
