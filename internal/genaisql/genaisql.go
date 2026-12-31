// Package genaisql is the ClickHouse text shared by every read that counts
// GenAI model calls over otel_traces: the AI hub's dashboards and alerts
// (pkg/obsbuiltin), the session list (pkg/obsquery) and release health's cost
// read (internal/obsbackend).
package genaisql

import (
	"strings"
	"time"

	"github.com/reliant-labs/forge/pkg/observe/genai"
)

// ParentLookback is how long before a read's range CountedCall's scope must
// start, so that the parent of a call at the start of the range is found.
// ParentLookbackSQL is the same as a ClickHouse interval.
const (
	ParentLookback    = time.Hour
	ParentLookbackSQL = "INTERVAL 1 HOUR"
)

func attr(key string) string { return "SpanAttributes['" + key + "']" }

// IsCall is a model call.
func IsCall() string {
	return attr(genai.AttrOperationName) + " IN ('" +
		strings.Join([]string{genai.OpChat, genai.OpTextCompletion, genai.OpGenerateContent, genai.OpEmbeddings}, "', '") + "')"
}

// answers is a model call that stands for the ones under it: it reports
// tokens, or it failed (a cancellation is no failure). One that does neither
// was opened by an app that never set its usage, or was cancelled before the
// usage came: the tokens are then only on the span below it.
var answers = "(toUInt64OrZero(" + attr(genai.AttrUsageInputTokens) + ") + toUInt64OrZero(" + attr(genai.AttrUsageOutputTokens) + ") > 0" +
	" OR (StatusCode IN ('Error', 'STATUS_CODE_ERROR') AND " + attr(genai.AttrErrorType) + " != '" + genai.ErrorTypeCanceled + "'))"

// CountedCall is a model call that counts: one whose direct parent is not
// itself a model call that answers for it. An app that opens a chat span
// around a client library that writes its own has two spans for one call, and
// only the app's counts.
//
// table is otel_traces as the statement names it. scope is the statement's
// environment and range, the range starting ParentLookback earlier. A parent
// that is not in it (never stored, or not yet) hides nothing. environment is
// the row's environment expression; a parent in another environment never
// answers for this call, even when both environments are in scope.
//
// The ids are compared by hash: 8 bytes a call in memory, not three strings.
func CountedCall(table, scope, environment string) string {
	return "(" + IsCall() + " AND cityHash64(" + environment + ", TraceId, ParentSpanId) NOT IN (SELECT cityHash64(" + environment + ", TraceId, SpanId) FROM " + table +
		" WHERE " + scope + " AND mapContains(SpanAttributes, '" + genai.AttrOperationName + "') AND " + IsCall() + " AND " + answers + "))"
}
