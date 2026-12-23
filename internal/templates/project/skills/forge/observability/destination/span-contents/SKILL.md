---
name: observability/destination/span-contents
description: What a database span carries and never carries — no bind values (every literal becomes ?), and for a failed statement no error text: the SQLSTATE as error.type and db.response.status_code, a status like "UniqueViolation (SQLSTATE 23505)", the schema, table, column and constraint names Postgres reports, or a fixed kind for errors that are not from Postgres. Which spans and logs still hold an error's full text.
---

# What a database span carries

Telemetry leaves the process, so the driver tracer (`pkg/observe/dbtrace`: `dbtrace.Open`, `dbtrace.OpenDB`, `serverkit.OpenDB`, and `dbtrace.NewPgxTracer()` for a native pgx pool) never records user data on a span.

**Bind values.** `db.query.text` (and `db.statement`) is the statement with every literal replaced by `?`; bind arguments are never read. The ORM's own spans record the statement with `?` placeholders. A literal you write into SQL text by hand reaches an ORM span on a pool that is not driver-traced.

**A failed statement.** A Postgres error's message, DETAIL, HINT and WHERE can quote the values the statement carried (`invalid input syntax for type uuid: "…"`, `Key (email)=(…) already exists`), so none of them, nor the internal query, is recorded. The span carries:

| What | Where |
|---|---|
| the SQLSTATE | `error.type` and `db.response.status_code` (`23505`) |
| the condition | the status description and the exception event's `exception.message`: `UniqueViolation (SQLSTATE 23505)`; `PostgresError (SQLSTATE …)` for a code with no condition name |
| the error's Go type | the exception event's `exception.type` (`*pgconn.PgError`) |
| the names Postgres reports | `db.postgresql.schema.name`, `db.postgresql.table.name`, `db.postgresql.column.name`, `db.postgresql.constraint.name`, each only when present |

An error that is not from Postgres is a fixed kind in `error.type`, the status and `exception.message`: `connection_unavailable` (the dial failed), `context_canceled`, `context_deadline_exceeded`, `connection_lost` (the connection broke or was closed), `timeout`, or `_OTHER`. A driver's own error can quote an argument it could not encode, so `_OTHER` never carries text either. The error your code gets back is unchanged.

Find failed statements by kind: `forge obs traces <env> --errors --filter error.type=23505`. The issue a failed statement becomes is titled by its condition, and its cause is still the SQLSTATE.

**What still holds an error's full text.** Only the driver tracer's spans are described this way. A span your own code fails with the error (`observe.RecordSpanError`, an instrumented component's span, the RPC interceptors' server span, the ORM's `orm.*` spans) records `err.Error()`, and a log line that carries the error (the RPC and component log middleware log every failure with it) holds its text and `exception.message`.
