package observe

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	connectv2 "connectrpc.com/connect/v2"
	"connectrpc.com/otelconnect"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	_ "google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"
	_ "google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/reliant-labs/forge/pkg/svcerr"
)

// forensicsProto declares a request with every kind of field a request can
// hold, and google.type's Date and Month, which Go code may not have linked.
const forensicsProto = `
name: "rpc_forensics_test.proto" package: "rpcforensics" syntax: "proto3"
dependency: ["google/protobuf/any.proto", "google/protobuf/struct.proto", "google/protobuf/wrappers.proto", "google_type_test.proto"]
enum_type { name: "State" value { name: "STATE_UNSPECIFIED" number: 0 } value { name: "STATE_OPEN" number: 1 } }
message_type {
  name: "Request"
  field { name: "customer_id" number: 1 type: TYPE_STRING label: LABEL_OPTIONAL }
  field { name: "note" number: 2 type: TYPE_STRING label: LABEL_OPTIONAL }
  field { name: "amount" number: 3 type: TYPE_INT64 label: LABEL_OPTIONAL }
  field { name: "gift" number: 4 type: TYPE_BOOL label: LABEL_OPTIONAL }
  field { name: "state" number: 5 type: TYPE_ENUM type_name: ".rpcforensics.State" label: LABEL_OPTIONAL }
  field { name: "email" number: 6 type: TYPE_STRING label: LABEL_OPTIONAL options { debug_redact: true } }
  field { name: "password" number: 7 type: TYPE_STRING label: LABEL_OPTIONAL }
  field { name: "pin" number: 8 type: TYPE_INT32 label: LABEL_OPTIONAL }
  field { name: "session" number: 9 type: TYPE_MESSAGE type_name: ".rpcforensics.Session" label: LABEL_OPTIONAL }
  field { name: "otp" number: 10 type: TYPE_MESSAGE type_name: ".google.protobuf.Int64Value" label: LABEL_OPTIONAL }
  field { name: "max_tokens" number: 11 type: TYPE_MESSAGE type_name: ".google.protobuf.Int64Value" label: LABEL_OPTIONAL }
  field { name: "nickname" number: 12 type: TYPE_MESSAGE type_name: ".google.protobuf.StringValue" label: LABEL_OPTIONAL }
  field { name: "tag_ids" number: 13 type: TYPE_STRING label: LABEL_REPEATED }
  field { name: "labels" number: 14 type: TYPE_MESSAGE type_name: ".rpcforensics.Request.LabelsEntry" label: LABEL_REPEATED }
  field { name: "blob" number: 15 type: TYPE_BYTES label: LABEL_OPTIONAL }
  field { name: "metadata" number: 16 type: TYPE_MESSAGE type_name: ".google.protobuf.Struct" label: LABEL_OPTIONAL }
  field { name: "anything" number: 17 type: TYPE_MESSAGE type_name: ".google.protobuf.Value" label: LABEL_OPTIONAL }
  field { name: "payload" number: 18 type: TYPE_MESSAGE type_name: ".google.protobuf.Any" label: LABEL_OPTIONAL }
  field { name: "birthday" number: 19 type: TYPE_MESSAGE type_name: ".google.type.Date" label: LABEL_OPTIONAL }
  field { name: "birth_month" number: 20 type: TYPE_ENUM type_name: ".google.type.Month" label: LABEL_OPTIONAL }
  field { name: "parent" number: 21 type: TYPE_MESSAGE type_name: ".rpcforensics.Request" label: LABEL_OPTIONAL }
  field { name: "history" number: 22 type: TYPE_MESSAGE type_name: ".rpcforensics.Request" label: LABEL_REPEATED }
  field { name: "phone" number: 23 type: TYPE_INT64 label: LABEL_OPTIONAL }
  field { name: "latitude" number: 24 type: TYPE_DOUBLE label: LABEL_OPTIONAL }
  field { name: "passport_id" number: 25 type: TYPE_STRING label: LABEL_OPTIONAL }
  field { name: "salary" number: 26 type: TYPE_MESSAGE type_name: ".google.protobuf.Int64Value" label: LABEL_OPTIONAL }
  nested_type {
    name: "LabelsEntry" options { map_entry: true }
    field { name: "key" number: 1 type: TYPE_STRING label: LABEL_OPTIONAL }
    field { name: "value" number: 2 type: TYPE_STRING label: LABEL_OPTIONAL }
  }
}
message_type {
  name: "Session"
  field { name: "id" number: 1 type: TYPE_STRING label: LABEL_OPTIONAL }
  field { name: "device" number: 2 type: TYPE_MESSAGE type_name: ".rpcforensics.Device" label: LABEL_OPTIONAL }
  field { name: "active" number: 3 type: TYPE_BOOL label: LABEL_OPTIONAL }
}
message_type {
  name: "Device"
  field { name: "device_id" number: 1 type: TYPE_STRING label: LABEL_OPTIONAL }
  field { name: "code" number: 2 type: TYPE_INT32 label: LABEL_OPTIONAL }
}`

const googleTypeProto = `
name: "google_type_test.proto" package: "google.type" syntax: "proto3"
enum_type { name: "Month" value { name: "MONTH_UNSPECIFIED" number: 0 } value { name: "MARCH" number: 3 } }
message_type { name: "Date" field { name: "year" number: 1 type: TYPE_INT32 label: LABEL_OPTIONAL } }`

func forensicsRequestDesc(t *testing.T) protoreflect.MessageDescriptor {
	t.Helper()
	files := new(protoregistry.Files)
	for _, path := range []string{"google/protobuf/any.proto", "google/protobuf/struct.proto", "google/protobuf/wrappers.proto"} {
		fd, err := protoregistry.GlobalFiles.FindFileByPath(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := files.RegisterFile(fd); err != nil {
			t.Fatal(err)
		}
	}
	var last protoreflect.FileDescriptor
	for _, text := range []string{googleTypeProto, forensicsProto} {
		fdp := &descriptorpb.FileDescriptorProto{}
		if err := prototext.Unmarshal([]byte(text), fdp); err != nil {
			t.Fatal(err)
		}
		fd, err := protodesc.NewFile(fdp, files)
		if err != nil {
			t.Fatal(err)
		}
		if err := files.RegisterFile(fd); err != nil {
			t.Fatal(err)
		}
		last = fd
	}
	return last.Messages().ByName("Request")
}

func forensicsRequest(t *testing.T, text string) *dynamicpb.Message {
	t.Helper()
	m := dynamicpb.NewMessage(forensicsRequestDesc(t))
	if err := prototext.Unmarshal([]byte(text), m); err != nil {
		t.Fatal(err)
	}
	return m
}

// forensicsCall makes one unary call of msg through the interceptor under
// test, whose handler does what handle does.
type forensicsCall func(ctx context.Context, msg *dynamicpb.Message, handle func() error) error

// forensicsCalls are the interceptors that own a server span, in both connect
// majors: the Tracer slot's, and the one inside the Trace slot, whose span is
// already open.
func forensicsCalls(tracer trace.Tracer, policy serverSpanPolicy) map[string]forensicsCall {
	inSpan := func(call forensicsCall) forensicsCall {
		return func(ctx context.Context, msg *dynamicpb.Message, handle func() error) error {
			ctx, span := tracer.Start(ctx, "/shop.v1.Orders/Place")
			defer span.End()
			return call(ctx, msg, handle)
		}
	}
	v1 := func(i connect.Interceptor) forensicsCall {
		return func(ctx context.Context, msg *dynamicpb.Message, handle func() error) error {
			_, err := i.WrapUnary(func(context.Context, connect.AnyRequest) (connect.AnyResponse, error) {
				return nil, handle()
			})(ctx, connect.NewRequest(msg))
			return err
		}
	}
	v2 := func(i connectv2.ServerInterceptor) forensicsCall {
		return func(ctx context.Context, msg *dynamicpb.Message, handle func() error) error {
			return i(func(_ context.Context, _ connectv2.Spec, stream connectv2.ServerStream) error {
				if err := stream.Receive(dynamicpb.NewMessage(msg.Descriptor())); err != nil {
					return err
				}
				return handle()
			})(ctx, connectv2.Spec{Procedure: "/shop.v1.Orders/Place", StreamType: connectv2.StreamTypeUnary}, oneMessage{msg: msg})
		}
	}
	span := requestSpan{policy: policy}
	return map[string]forensicsCall{
		"v1 tracer slot": v1(newTracingInterceptor(tracer, policy)),
		"v1 trace slot":  inSpan(v1(span)),
		"v2 tracer slot": v2(newTracingInterceptorV2(tracer, policy)),
		"v2 trace slot":  inSpan(v2(requestSpanV2(span))),
	}
}

type oneMessage struct {
	connectv2.ServerStream
	msg proto.Message
}

func (s oneMessage) Receive(into any) error {
	proto.Merge(into.(proto.Message), s.msg)
	return nil
}

// recordFailedRequests is what the generated middleware package's init does.
func recordFailedRequests(t *testing.T) {
	t.Helper()
	RecordFailedRequests()
	t.Cleanup(func() { failedRequestsRecorded.Store(false) })
}

func forensicsPolicy(opts ...ComponentSpanOption) serverSpanPolicy {
	return serverSpanPolicy{forensics: &requestForensics{policy: newSpanPolicy(opts)}}
}

func recordedTracer(t *testing.T) (trace.Tracer, *tracetest.SpanRecorder) {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	return tp.Tracer("test"), rec
}

// recordedArgs is the one forensics event of s, without the key prefix.
func recordedArgs(t *testing.T, s sdktrace.ReadOnlySpan) map[string]string {
	t.Helper()
	events := forensicsEvents(s)
	if len(events) != 1 {
		t.Fatalf("%d forensics events, want 1", len(events))
	}
	out := map[string]string{}
	for _, kv := range events[0].Attributes {
		out[strings.TrimPrefix(string(kv.Key), ForensicsArgPrefix)] = kv.Value.Emit()
	}
	return out
}

// A server fault records the request's shape on the server span: values only
// where the schema bounds them, and nothing of a free-form structure, a time or
// anything under a secret's name.
func TestRPCForensicsRecordsTheRedactedRequest(t *testing.T) {
	recordFailedRequests(t)
	msg := forensicsRequest(t, `
customer_id: "cus_42" note: "leave it with the neighbour" amount: 1999 gift: true state: STATE_OPEN
email: "ada@example.com" password: "hunter2" pin: 4321
session { id: "sess-9f3c" active: true device { device_id: "dev-77" code: 5150 } }
otp { value: 998877 } max_tokens { value: 512 } nickname { value: "Addy" }
tag_ids: "vip" tag_ids: "oslo" labels { key: "password" value: "hunter3" } blob: "\x01\x02\x03"
metadata { fields { key: "ssn" value { string_value: "078-05-1120" } } }
anything { number_value: 4155550100 } payload { type_url: "type.example.com/Private" value: "\x0a\x05Jane!" }
birthday { year: 1987 } birth_month: MARCH
parent { customer_id: "Jane Doe" parent { parent { note: "too deep" } } }
history { note: "earlier" }
phone: 4155550100 latitude: 59.9139 passport_id: "X1234567" salary { value: 85000 }`)
	want := map[string]string{
		"forensics.reason": "error",
		"customer_id":      "cus_42", "note": "[len=27]", "amount": "1999", "gift": "true", "state": "STATE_OPEN",
		"password": "[len=7]", "pin": "[len=4]",
		"session.id": "[len=9]", "session.active": "true", "session.device.device_id": "[len=6]", "session.device.code": "[len=4]",
		"otp.value": "[len=6]", "max_tokens.value": "512", "nickname.value": "[len=4]",
		"tag_ids": "[count=2]", "labels": "[count=1]", "blob": "[len=3]",
		"metadata.fields": "[count=1]", "anything.number_value": "[len=10]", "payload.type_url": "[len=24]", "payload.value": "[len=7]",
		"birthday": "[type=Date]", "birth_month": "[type=Month]",
		"parent.customer_id": "[len=8]", "parent.parent.parent": "[message]",
		"history": "[count=1]",
		"phone":   "[len=10]", "latitude": "[len=7]", "passport_id": "[len=8]", "salary.value": "[len=5]",
	}
	tracer, rec := recordedTracer(t)
	for name, call := range forensicsCalls(tracer, forensicsPolicy()) {
		t.Run(name, func(t *testing.T) {
			rec.Reset()
			fault := svcerr.Internal("db down")
			if err := call(context.Background(), msg, func() error { return fault }); !errors.Is(err, fault) {
				t.Fatalf("err = %v, want the handler's", err)
			}
			if got := recordedArgs(t, rec.Ended()[0]); !maps.Equal(got, want) {
				t.Errorf("recorded %v\nwant %v", got, want)
			}
		})
	}
}

// Only a server fault records. An answer, a refusal, a cancellation and an
// expected close do not, and the rate is per procedure.
func TestRPCForensicsOnlyServerFaultsAtALimitedRate(t *testing.T) {
	recordFailedRequests(t)
	msg := forensicsRequest(t, `customer_id: "cus_42"`)
	tracer, rec := recordedTracer(t)
	now := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return now }
	for name := range forensicsCalls(tracer, forensicsPolicy()) {
		t.Run(name, func(t *testing.T) {
			call := forensicsCalls(tracer, forensicsPolicy(withSpanClock(clock), WithForensicsRate(2, time.Minute)))[name]
			events := func(errs ...error) (n int) {
				rec.Reset()
				for _, err := range errs {
					_ = call(context.Background(), msg, func() error { return err })
				}
				for _, s := range rec.Ended() {
					n += len(forensicsEvents(s))
				}
				return n
			}
			if n := events(nil, svcerr.InvalidArgument("bad sku"), svcerr.NotFound("no order"), context.Canceled,
				svcerr.ExpectedClose(svcerr.Unavailable("idle"), "peer_idle")); n != 0 {
				t.Errorf("%d events for calls that are no server fault", n)
			}
			fault := errors.New("db down")
			if n := events(fault, fault, fault, fault); n != 2 {
				t.Errorf("%d events for four faults, want the burst of 2", n)
			}
			now = now.Add(time.Minute)
			if n := events(fault, fault); n != 1 {
				t.Errorf("%d events a minute later, want 1", n)
			}
		})
	}
}

// A panicking handler's request is recorded, and the panic goes on unwinding
// with its own value.
func TestRPCForensicsRecordsAPanicAndLetsItPropagate(t *testing.T) {
	recordFailedRequests(t)
	msg := forensicsRequest(t, `customer_id: "cus_42" note: "hello"`)
	tracer, rec := recordedTracer(t)
	for name, call := range forensicsCalls(tracer, forensicsPolicy()) {
		t.Run(name, func(t *testing.T) {
			rec.Reset()
			boom := errors.New("index out of range")
			func() {
				defer func() {
					if r := recover(); r != any(boom) {
						t.Errorf("recovered %v, want the handler's own panic value", r)
					}
				}()
				_ = call(context.Background(), msg, func() error { panic(boom) })
			}()
			if got := recordedArgs(t, rec.Ended()[0]); got["customer_id"] != "cus_42" || got["note"] != "[len=5]" || got[AttrForensicsReason] != "error" {
				t.Errorf("recorded %v", got)
			}
		})
	}
}

// Through the whole chain, over the wire: recovery sits inside the server
// span, so a panic arrives there as the error the client gets.
func TestRPCForensicsThroughTheChain(t *testing.T) {
	recordFailedRequests(t)
	request, err := structpb.NewStruct(map[string]any{"password": "hunter2"})
	if err != nil {
		t.Fatal(err)
	}
	handlers := map[string]func() error{
		"fault":      func() error { return svcerr.Internal("db down") },
		"panic":      func() error { panic("boom") },
		"user error": func() error { return svcerr.NotFound("no such order") },
	}
	servers := map[string]func(t *testing.T, tp trace.TracerProvider, handle func() error) error{
		"v1": func(t *testing.T, tp trace.TracerProvider, handle func() error) error {
			slot, err := otelconnect.NewInterceptor(otelconnect.WithTracerProvider(tp), otelconnect.WithoutMetrics())
			if err != nil {
				t.Fatal(err)
			}
			mux := http.NewServeMux()
			mux.Handle(unaryStatusProcedure, connect.NewUnaryHandler(unaryStatusProcedure,
				func(context.Context, *connect.Request[structpb.Struct]) (*connect.Response[structpb.Struct], error) {
					return nil, handle()
				}, connect.WithInterceptors(Chain(Deps{Trace: slot})...)))
			srv := httptest.NewServer(mux)
			defer srv.Close()
			_, err = connect.NewClient[structpb.Struct, structpb.Struct](srv.Client(), srv.URL+unaryStatusProcedure).
				CallUnary(context.Background(), connect.NewRequest(request))
			return err
		},
		"v2": func(t *testing.T, tp trace.TracerProvider, handle func() error) error {
			slot, err := otelconnect.NewServerInterceptor(otelconnect.WithTracerProvider(tp), otelconnect.WithoutMetrics())
			if err != nil {
				t.Fatal(err)
			}
			s := serveV2(t, v2Handlers{unary: func(context.Context) error { return handle() }}, ChainV2(DepsV2{Trace: slot})...)
			return s.client.CallUnary(context.Background(), v2UnarySpec, request, &structpb.Struct{})
		},
	}
	for major, serve := range servers {
		for outcome, handle := range handlers {
			t.Run(major+" "+outcome, func(t *testing.T) {
				// The span ends just after the client has its answer.
				ended := make(chan sdktrace.ReadOnlySpan, 1)
				tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(onEnd(ended)))
				if err := serve(t, tp, handle); err == nil {
					t.Fatal("the call did not fail")
				}
				select {
				case s := <-ended:
					if outcome == "user error" {
						if n := len(forensicsEvents(s)); n != 0 {
							t.Errorf("%d events for a user error", n)
						}
						return
					}
					want := map[string]string{AttrForensicsReason: "error", "fields": "[count=1]"}
					if got := recordedArgs(t, s); !maps.Equal(got, want) {
						t.Errorf("recorded %v, want %v", got, want)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("no server span")
				}
			})
		}
	}
}

type onEnd chan sdktrace.ReadOnlySpan

func (onEnd) OnStart(context.Context, sdktrace.ReadWriteSpan) {}
func (c onEnd) OnEnd(s sdktrace.ReadOnlySpan)                 { c <- s }
func (onEnd) Shutdown(context.Context) error                  { return nil }
func (onEnd) ForceFlush(context.Context) error                { return nil }

// Upgrading the library alone records nothing new, whatever forge.yaml says;
// the generated call turns it on; FORGE_OBSERVE_FORENSICS=off always wins. A
// project with observability.forensics: false has neither the call nor, on its
// components, captured arguments, before and after it generates again.
func TestForensicsSwitches(t *testing.T) {
	for name, tc := range map[string]struct {
		generatedCall, captured, envOff bool
		rpcs, panics, componentErrors   int
	}{
		"library upgraded, not generated":                   {captured: true, componentErrors: 1},
		"library upgraded, not generated, forensics: false": {},
		"generated":                       {generatedCall: true, captured: true, rpcs: 4, panics: 1, componentErrors: 1},
		"generated, forensics: false":     {},
		"generated, off by env":           {generatedCall: true, captured: true, envOff: true},
		"library upgraded and off by env": {captured: true, envOff: true},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.generatedCall {
				recordFailedRequests(t)
			}
			if tc.envOff {
				env := envForensics
				t.Cleanup(func() { envForensics = env })
				envForensics = func() bool { return envSwitchOn("off") }
			}
			msg := forensicsRequest(t, `customer_id: "cus_42"`)
			fault := errors.New("db down")
			withArgs := func(spans []sdktrace.ReadOnlySpan) (n int) {
				for _, s := range spans {
					for _, e := range forensicsEvents(s) {
						if len(e.Attributes) > 1 { // more than the reason
							n++
						}
					}
				}
				return n
			}

			tracer, rec := recordedTracer(t)
			for _, call := range forensicsCalls(tracer, forensicsPolicy()) {
				_ = call(context.Background(), msg, func() error { return fault })
			}
			if n := withArgs(rec.Ended()); n != tc.rpcs {
				t.Errorf("%d of 4 failed rpcs recorded their request, want %d", n, tc.rpcs)
			}

			component := func(fn ComponentOp) int {
				chain, rec := newRecordedChain(t)
				func() {
					defer func() { _ = recover() }()
					op := NewOp("checkout.Do", "", "")
					if tc.captured {
						_ = RunOp(chain, context.Background(), op, testArgs{orderID: "ord_1"}, fn)
					} else {
						_ = RunOp(chain, context.Background(), op, NoArgs{}, fn)
					}
				}()
				return withArgs(rec.Ended())
			}
			if n := component(func(context.Context) error { return fault }); n != tc.componentErrors {
				t.Errorf("a failed component call recorded %d, want %d", n, tc.componentErrors)
			}
			if n := component(func(context.Context) error { panic("boom") }); n != tc.panics {
				t.Errorf("a panicking component call recorded %d, want %d", n, tc.panics)
			}
		})
	}
}

// Whatever a request holds, no text in it reaches the event: not a string, a
// map key, bytes, or anything inside a free-form structure, and the keys are
// the schema's own names.
func TestForensicsPropertyNoFreeTextIsRecorded(t *testing.T) {
	desc := forensicsRequestDesc(t)
	names := schemaNames(desc, map[protoreflect.FullName]bool{})
	shape := regexp.MustCompile(`^(\[(len|count)=\d+\]|\[message\]|\[type=[A-Za-z]+\]|-?\d+|true|false|STATE_[A-Z]+|NULL_VALUE)$`)
	recorded := 0
	for seed := range uint64(500) {
		g := &textGen{r: rand.New(rand.NewPCG(seed, 1))} //nolint:gosec // reproducible test data
		msg := g.message(dynamicpb.NewMessageType(desc).New(), 4)
		r := &ForensicRecorder{}
		r.Proto([]string{"", "req"}[seed%2], msg.Interface())
		for _, kv := range r.attrs {
			key, value := strings.TrimPrefix(string(kv.Key), ForensicsArgPrefix), kv.Value.Emit()
			if !shape.MatchString(value) {
				t.Fatalf("seed %d: %s = %q is no shape, number, bool or enum name", seed, key, value)
			}
			for _, part := range strings.Split(strings.TrimPrefix(key, "req."), ".") {
				if !names[part] {
					t.Fatalf("seed %d: key %q names no field of the schema", seed, key)
				}
			}
			recorded++
		}
	}
	if recorded < 5000 {
		t.Fatalf("only %d attributes recorded: the messages exercise little", recorded)
	}
}

func schemaNames(md protoreflect.MessageDescriptor, seen map[protoreflect.FullName]bool) map[string]bool {
	out := map[string]bool{}
	if seen[md.FullName()] {
		return out
	}
	seen[md.FullName()] = true
	for i := range md.Fields().Len() {
		fd := md.Fields().Get(i)
		out[string(fd.Name())] = true
		if fd.Message() != nil {
			maps.Copy(out, schemaNames(fd.Message(), seen))
		}
	}
	return out
}

// textGen fills a message at random. Every string is text no ID is written
// with, and every number small enough not to be taken for one.
type textGen struct{ r *rand.Rand }

func (g *textGen) text() string {
	texts := []string{"Jane Doe %d", "jane.doe+%d@example.com", "call me, %d", "Zoë%d", "{\"password\":\"hunter%d\"}", "+4755%d", "line\n%d", "50%% of %d"}
	return fmt.Sprintf(texts[g.r.IntN(len(texts))], g.r.IntN(1e6))
}

func (g *textGen) message(m protoreflect.Message, depth int) protoreflect.Message {
	fields := m.Descriptor().Fields()
	for _, i := range g.r.Perm(fields.Len()) {
		fd := fields.Get(i)
		if g.r.IntN(3) == 0 || depth == 0 {
			continue
		}
		switch {
		case fd.IsMap():
			for range g.r.IntN(3) {
				v := protoreflect.ValueOfString(g.text())
				if fd.MapValue().Message() != nil {
					v = protoreflect.ValueOfMessage(g.message(m.Mutable(fd).Map().NewValue().Message(), depth-1))
				}
				m.Mutable(fd).Map().Set(protoreflect.ValueOfString(g.text()).MapKey(), v)
			}
		case fd.IsList():
			for range g.r.IntN(3) {
				l := m.Mutable(fd).List()
				if fd.Message() != nil {
					l.Append(protoreflect.ValueOfMessage(g.message(l.NewElement().Message(), depth-1)))
				} else {
					l.Append(protoreflect.ValueOfString(g.text()))
				}
			}
		case fd.Message() != nil:
			m.Set(fd, protoreflect.ValueOfMessage(g.message(m.NewField(fd).Message(), depth-1)))
		default:
			m.Set(fd, g.scalar(fd))
		}
	}
	return m
}

func (g *textGen) scalar(fd protoreflect.FieldDescriptor) protoreflect.Value {
	switch fd.Kind() {
	case protoreflect.StringKind:
		return protoreflect.ValueOfString(g.text())
	case protoreflect.BytesKind:
		return protoreflect.ValueOfBytes([]byte(g.text()))
	case protoreflect.BoolKind:
		return protoreflect.ValueOfBool(g.r.IntN(2) == 0)
	case protoreflect.EnumKind:
		values := fd.Enum().Values()
		return protoreflect.ValueOfEnum(values.Get(g.r.IntN(values.Len())).Number())
	case protoreflect.Int32Kind:
		return protoreflect.ValueOfInt32(g.r.Int32N(1e6))
	case protoreflect.Int64Kind:
		return protoreflect.ValueOfInt64(g.r.Int64N(1e6))
	case protoreflect.DoubleKind:
		return protoreflect.ValueOfFloat64(g.r.Float64() * 1e6)
	}
	panic("the test schema has no " + fd.Kind().String())
}

// A request of any size records at most MaxForensicAttrs fields, each short.
func TestRPCForensicsIsBounded(t *testing.T) {
	recordFailedRequests(t)
	msg := forensicsRequest(t, `customer_id: "`+strings.Repeat("a-", 4096)+`" note: "n" amount: 1 gift: true state: STATE_OPEN password: "p" pin: 1
session { id: "s" active: true device { device_id: "d" code: 1 } } otp { value: 1 } max_tokens { value: 1 } nickname { value: "n" }
parent { customer_id: "c" note: "n" amount: 1 gift: true state: STATE_OPEN password: "p" pin: 1 session { id: "s" active: true device { device_id: "d" code: 1 } }
  parent { customer_id: "c" note: "n" amount: 1 gift: true state: STATE_OPEN password: "p" pin: 1 blob: "b" tag_ids: "t" } }`)
	tracer, rec := recordedTracer(t)
	call := forensicsCalls(tracer, forensicsPolicy())["v1 tracer slot"]
	_ = call(context.Background(), msg, func() error { return errors.New("db down") })
	got := recordedArgs(t, rec.Ended()[0])
	if got[AttrForensicsTruncated] != "true" || len(got) != MaxForensicAttrs+2 {
		t.Errorf("%d attributes, truncated=%q, want %d and true: %v", len(got), got[AttrForensicsTruncated], MaxForensicAttrs+2, slices.Sorted(maps.Keys(got)))
	}
	for k, v := range got {
		if len(v) > MaxForensicValue+len("…") {
			t.Errorf("%s: %d bytes recorded", k, len(v))
		}
	}
}
