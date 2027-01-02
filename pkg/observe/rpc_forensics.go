// File: rpc_forensics.go — what a server span records about a failed RPC: its
// redacted request.
//
// A unary RPC that ends with a server fault, or panics, gets the component
// span's forge.forensics event on its server span: forensics.reason=error and
// the request message's fields at the top level (forensics.arg.customer_id),
// where the browser runtime puts them for the same call. The rules, the limits
// and the rate are component_forensics.go's, the rate per procedure instead of
// per op. A user error, a cancellation and an expected close record nothing,
// and neither does a stream.
//
// The request is read only after the call has failed. A panic is seen from a
// defer that does not recover it, so the recovery interceptor outside gets the
// same value and the same stack.
//
// Nothing here records until the project's generated code calls
// RecordFailedRequests: upgrading the library alone must not start recording,
// least of all in a project whose forge.yaml says observability.forensics:
// false. `forge generate` writes the call unless it says so, or
// forensics_requests: false, which keeps the arguments of component calls.
// FORGE_OBSERVE_FORENSICS=off wins over it, and stops component calls too.

package observe

import (
	"sync"
	"sync/atomic"

	connectv2 "connectrpc.com/connect/v2"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/reflect/protoreflect"
)

var failedRequestsRecorded atomic.Bool

// RecordFailedRequests makes this process record the redacted request of a
// unary RPC that ends with a server fault or panics, and the arguments of a
// component call that panics. The middleware package `forge generate` writes
// calls it, unless forge.yaml sets observability.forensics or
// observability.forensics_requests to false. EnvForensics set to off wins over
// it.
func RecordFailedRequests() { failedRequestsRecorded.Store(true) }

// envForensics reads EnvForensics once.
var envForensics = sync.OnceValue(func() bool { return envSwitchOn(envValue(EnvForensics)) })

func recordsFailedRequests() bool { return failedRequestsRecorded.Load() && envForensics() }

// requestForensics records the requests of one interceptor's failed unary
// calls. A nil one records nothing.
type requestForensics struct {
	policy   *spanPolicy
	limiters sync.Map // procedure → *forensicsLimiter
}

// wants reports whether a failure on span would be recorded, so that a call
// whose request has to be captured on the way in is only wrapped when it can
// matter.
func (f *requestForensics) wants(span trace.Span) bool {
	return f != nil && recordsFailedRequests() && span.IsRecording()
}

// record adds the event for a call of procedure that ended with err. A caller
// defers it with err preset to errHandlerPanicked, which a panicking call
// never overwrites. A request that is not a proto message, or was never
// received, records nothing; request is not called for a call that succeeded.
func (f *requestForensics) record(span trace.Span, procedure string, request func() any, err error) {
	if err == nil || !f.wants(span) {
		return
	}
	msg, ok := request().(protoreflect.ProtoMessage)
	reason := forensicsReason(err, false)
	if !ok || reason == "" {
		return
	}
	limiter, _ := f.limiters.LoadOrStore(procedure, &forensicsLimiter{})
	f.policy.recordForensics(span, limiter.(*forensicsLimiter), func(r *ForensicRecorder) { r.Proto("", msg) }, reason)
}

// requestTapV2 remembers the request a connect-go v2 unary handler received:
// v2 hands an interceptor the stream, not the message.
type requestTapV2 struct {
	connectv2.ServerStream
	request any
}

func (s *requestTapV2) received() any { return s.request }

func (s *requestTapV2) Receive(msg any) error {
	err := s.ServerStream.Receive(msg)
	if err == nil && s.request == nil {
		s.request = msg
	}
	return err
}
