package dbtrace

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"reflect"
	"syscall"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// A FAILED STATEMENT IS RECORDED BY WHAT KIND OF FAILURE IT IS, NEVER BY ITS
// TEXT. The rule that keeps bind arguments off a span applies to errors too:
// a Postgres error's message, DETAIL, HINT and WHERE can quote the values the
// statement carried ("invalid input syntax for type uuid: …", "Key (email)=(…)
// already exists"), and a driver's own errors can quote an argument it could
// not encode. So a failed span carries:
//
//   - status Error, described as "<condition> (SQLSTATE <code>)" for a
//     Postgres error — "UniqueViolation (SQLSTATE 23505)" — or the error's kind
//     otherwise (below);
//   - one exception event with that same description as exception.message and
//     the error's Go type as exception.type, the type the SDK's RecordError
//     would have written;
//   - error.type: the SQLSTATE for a Postgres error, else the kind;
//   - for a Postgres error, db.response.status_code (the SQLSTATE) and, when
//     Postgres names them, db.postgresql.schema.name, db.postgresql.table.name,
//     db.postgresql.column.name and db.postgresql.constraint.name. These are
//     schema identifiers, not data.
//
// The message, DETAIL, HINT, WHERE and the internal query are never recorded.
// The error the caller gets back is untouched: only the span is described.
//
// The kinds of an error that is not from Postgres, in the order they are
// tested:
//
//	connection_unavailable     no connection could be had (the dial failed)
//	context_canceled           the statement's context was canceled
//	context_deadline_exceeded  the statement's context ran out of time
//	connection_lost            the connection broke or was already closed
//	timeout                    a network timeout with no context verdict
//	_OTHER                     anything else
//
// The description keeps "(SQLSTATE <code>)" in the shape pgconn.PgError's own
// text has, so a reader that extracts the code from an exception message (the
// issue cause, `forge obs issues`) still finds it.

// Attribute keys a failed statement's span carries.
const (
	AttrErrorType      = "error.type"
	AttrResponseStatus = "db.response.status_code"
	AttrPGSchema       = "db.postgresql.schema.name"
	AttrPGTable        = "db.postgresql.table.name"
	AttrPGColumn       = "db.postgresql.column.name"
	AttrPGConstraint   = "db.postgresql.constraint.name"
)

// The error.type of a failed statement whose error is not from Postgres.
const (
	ErrorTypeConnectionUnavailable = "connection_unavailable"
	ErrorTypeCanceled              = "context_canceled"
	ErrorTypeDeadlineExceeded      = "context_deadline_exceeded"
	ErrorTypeConnectionLost        = "connection_lost"
	ErrorTypeTimeout               = "timeout"
	ErrorTypeOther                 = "_OTHER"
)

// pgErrorName is the description of a Postgres error whose SQLSTATE has no
// condition name (a code an application raised itself).
const pgErrorName = "PostgresError"

// describeError is what a failed span says about err: its description and
// its attributes. It reads no message text.
func describeError(err error) (string, []attribute.KeyValue) {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		code := pg.Code
		name := pgerrcode.Name(code)
		if name == "" {
			name = pgErrorName
		}
		attrs := []attribute.KeyValue{
			attribute.String(AttrErrorType, code),
			attribute.String(AttrResponseStatus, code),
		}
		for _, f := range []struct{ key, value string }{
			{AttrPGSchema, pg.SchemaName},
			{AttrPGTable, pg.TableName},
			{AttrPGColumn, pg.ColumnName},
			{AttrPGConstraint, pg.ConstraintName},
		} {
			if f.value != "" {
				attrs = append(attrs, attribute.String(f.key, f.value))
			}
		}
		return name + " (SQLSTATE " + code + ")", attrs
	}
	kind := errorKind(err)
	return kind, []attribute.KeyValue{attribute.String(AttrErrorType, kind)}
}

// errorKind is the kind of an error that is not from Postgres.
func errorKind(err error) string {
	var connect *pgconn.ConnectError
	var netErr net.Error
	switch {
	case errors.As(err, &connect):
		return ErrorTypeConnectionUnavailable
	case errors.Is(err, context.Canceled):
		return ErrorTypeCanceled
	case errors.Is(err, context.DeadlineExceeded):
		return ErrorTypeDeadlineExceeded
	case errors.Is(err, driver.ErrBadConn), errors.Is(err, sql.ErrConnDone),
		errors.Is(err, pgconn.ErrConnClosed), errors.Is(err, net.ErrClosed),
		errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF),
		errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		return ErrorTypeConnectionLost
	case errors.As(err, &netErr) && netErr.Timeout():
		return ErrorTypeTimeout
	}
	return ErrorTypeOther
}

// recordError marks span failed by err as the file comment says. It returns
// the description it set as the status, which safeSpan reapplies.
func recordError(span trace.Span, err error) string {
	desc, attrs := describeError(err)
	span.SetAttributes(attrs...)
	span.AddEvent("exception", trace.WithAttributes(
		attribute.String("exception.type", exceptionType(err)),
		attribute.String("exception.message", desc),
	))
	span.SetStatus(codes.Error, desc)
	return desc
}

// exceptionType is the exception.type the SDK's RecordError writes for err,
// so issue grouping on it is unchanged.
func exceptionType(err error) string {
	t := reflect.TypeOf(err)
	if t.PkgPath() == "" && t.Name() == "" {
		return t.String()
	}
	return fmt.Sprintf("%s.%s", t.PkgPath(), t.Name())
}

// THE database/sql PATH. otelsql records a failed statement itself, with
// span.RecordError(err) — the message as exception.message — and
// SetStatus(Error, ""). It offers no hook that replaces either, so the
// spans it opens come from a tracer whose spans route both through
// recordError: RecordError describes the error, and the Error status otelsql
// sets after it keeps that description.

// safeTracerProvider hands otelsql tracers whose spans record errors safely.
type safeTracerProvider struct{ trace.TracerProvider }

func (p safeTracerProvider) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	return safeTracer{p.TracerProvider.Tracer(name, opts...)}
}

type safeTracer struct{ trace.Tracer }

func (t safeTracer) Start(ctx context.Context, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	ctx, span := t.Tracer.Start(ctx, name, opts...)
	return ctx, &safeSpan{Span: span}
}

// safeSpan is a span whose RecordError never records an error's text. otelsql
// uses one statement's span from one goroutine at a time.
type safeSpan struct {
	trace.Span
	desc string
}

func (s *safeSpan) RecordError(err error, _ ...trace.EventOption) {
	if err == nil {
		return
	}
	s.desc = recordError(s.Span, err)
}

func (s *safeSpan) SetStatus(code codes.Code, description string) {
	if code == codes.Error && s.desc != "" {
		description = s.desc
	}
	s.Span.SetStatus(code, description)
}
