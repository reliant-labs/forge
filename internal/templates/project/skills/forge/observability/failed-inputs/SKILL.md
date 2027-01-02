---
name: observability/failed-inputs
description: The redacted inputs forge records when a call fails — the request of an RPC that ended with a server fault or panicked, the arguments of a component call — what is kept (numbers, booleans, enum names, IDs), what is only a length, what is left out, how to keep a field out (debug_redact), how long the records stay, what it costs, and how to turn it off (observability.forensics, observability.forensics_requests, FORGE_OBSERVE_FORENSICS).
---

# The inputs of a failed call

When a unary RPC ends with a server fault or its handler panics, its server span
records the request, redacted, in one `forge.forensics` event. A component call
that fails, panics or runs slow records its arguments the same way
(`observability/component-chain`). It is on by default and needs no code.

The generated middleware package turns it on (`observe.RecordFailedRequests()` in
`procedures_gen.go`). **A project made before forge recorded requests starts recording
them with its next `forge generate`.** To keep them off, set
`observability: {forensics_requests: false}` in `forge.yaml` before that run. Upgrading
the library alone records nothing new, and a project with `forensics: false` stays off. A
project that disowned `procedures_gen.go` calls it itself if it wants the recording. A
component call's panic needs the same call.

Read it with `forge obs trace <trace-id> <env>`: a line under the failing span, and
`forensics{}` on `errors[]` and the tree in `--json`.

```
/shop.v1.Orders/Place  ERROR db down
  ↳ arguments (error): amount=1999 customer_id=cus_42 note=[len=27] state=STATE_OPEN
```

**Nothing is recorded** for a call that succeeds, a user error (`InvalidArgument`,
`NotFound`, `PermissionDenied`, …), a cancellation, an expected close, or a
streaming RPC. Responses, headers and the caller's credentials never are.

## What is recorded

| Request field | Recorded |
|---|---|
| number, boolean, enum | its value; the enum's name |
| string named like an ID (`id`, `customer_id`, `orderID`, `*_uuid`) | its value, at most 128 bytes; only its length when it is not written like an ID ("Jane Doe") or looks like an email, an IP address or a credential |
| any other string, bytes | `[len=27]`, its length |
| list, map | `[count=3]`: no element, no map key |
| `Timestamp`, `Duration`, `google.type` dates and times | `[type=Timestamp]` |
| name that says secret (`password`, `api_key`, `session`, `pin`, …), and everything inside a message so named | a string's length, a number's digit count |
| name that says personal (`phone`, `mobile`, `salary`, `income`, `birth_year`, `age`, `national_id`, `tax_id`, `passport_id`, `card`, `account_number`, `iban`, `postal_code`, `zip`, `latitude`, `longitude`, …), and everything inside a message so named | the same; a count (`card_count`, `num_cards`) keeps its value |
| nested message, wrapper | its set fields, three levels deep |
| `Struct`, `Any`, `Value` | sizes only: `[count=N]` keys, `[len=N]`, a boolean |
| `[debug_redact = true]` | nothing, not even that it was set |
| field the caller left unset | nothing |

**The names are a list, and no list catches everything.** It is English, and it
matches whole words, so `page`, `usage` and `account_id` keep their value. A
personal number under any other name (`telefon`, `net_worth`) is recorded as it is,
and so is a one-word name used as an ID (`customer_id = "jane"`). The sure way to
keep a field out is to mark it:

```proto
int64 net_worth = 4 [debug_redact = true];
```

## How long it stays

A recorded input is part of the trace and lives as long as the trace. On Reliant's
hosted storage that is 30 days by default, and up to about 60 days counting backups.
**Purging a user (`observe.RequestPurge`) does not delete it**: a purge covers product
events, scores and captured AI content, not traces. Whoever may read the env's traces
can read it. A backend of your own keeps its own schedule.

## What it costs

At most 32 fields per event (`forensics.truncated` says there were more), usually
well under 1 KB, on a trace that is kept anyway because it failed. A procedure
records 5 events per process, then one a minute, so an outage adds at most 65 in its
first hour per procedure and replica. The request is read only after the call has
failed; if reading it fails, the event is dropped and the call answers as it would.

## Turn it off

| For | Do |
|---|---|
| requests of failed RPCs only | `observability: {forensics_requests: false}` in `forge.yaml`, then `forge generate` and deploy |
| requests and component arguments | `observability: {forensics: false}` in `forge.yaml`, then `forge generate` and deploy |
| one env or process | `FORGE_OBSERVE_FORENSICS=off` in the workload's `env`; no generate needed |
| one field | `[debug_redact = true]` |
| one component method's parameter | `// forge:no-capture <param>` |

The environment variable covers RPCs and components, and wins over everything else.
`forensics: false` wins over `forensics_requests: true`. With `forensics_requests:
false` a component call that fails or runs slow records its arguments as before; one
that panics records none. The browser records its own copy of a failed call's request
(`frontend-runtime/transport`); its switch is
`telemetry = forge.BrowserTelemetry {rpc_forensics = False}`.
