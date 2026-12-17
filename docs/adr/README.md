# Architecture Decision Records

One file per decision, numbered, never edited after acceptance. A decision
that turns out wrong is **superseded** by a new record, not rewritten. The
point of the log is to answer *why does this look the way it does*, and a
rewritten record cannot answer it.

Start from [`0000-template.md`](0000-template.md).

| # | Decision | Issues |
|---|---|---|
| [0001](0001-crawled-catalogs-are-published-as-regular.md) | A crawled catalog is published as REGULAR, never MASTER | network-adapter#76 |
| [0002](0002-the-crawl-signs-with-its-own-key.md) | The background crawl signs for itself, with the sign step's key under the same names | network-adapter#76 |
| [0003](0003-paging-a-crawl.md) | A crawl pages in the signed body and ends on the reported total | network-adapter#76 |
| [0004](0004-sending-a-request-to-another-network.md) | Sending a request addressed to another network: who decides, where it goes, whose key signs it | network-adapter#78 |
| [0005](0005-a-follow-up-read-after-the-call.md) | A follow-up read adds a second answer to the first | network-adapter#60 |
| [0006](0006-a-binding-may-carry-its-own-credential.md) | A binding may carry its own credential, and a second fixed header | |
| [0007](0007-a-capability-may-send-a-different-credential-per-action.md) | A capability may send a different credential per action | |
| [0008](0008-a-follow-up-read-may-be-a-get.md) | A follow-up read may be a GET keyed by query parameter | |
| [0009](0009-provider-envelopes-in-common.md) | Provider envelopes live in common, with capability hooks | network-adapter#60 |
| [0010](0010-an-action-served-by-another-participant.md) | An action served by another binding is named by its binding key | network-adapter#60 |
| [0011](0011-input-validation-in-capability-packs.md) | Input validation lives in the capability packs, not the mappings | network-adapter#60 |
| [0012](0012-upstream-refusals-400-or-502.md) | An upstream refusal is a 400 when its reason is known, else a 502 | network-adapter#60 |
