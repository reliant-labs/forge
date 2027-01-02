package cli

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/reliant-labs/forge/internal/cloud"
)

// busyCaller refuses with refusal `refusals` times, then answers.
type busyCaller struct {
	refusals int
	refusal  *cloud.Error
	calls    int
}

func (f *busyCaller) Call(_ context.Context, _ string, _, out any) error {
	f.calls++
	if f.calls <= f.refusals {
		return f.refusal
	}
	return json.Unmarshal([]byte(queryDatabaseReply), out)
}

func inFlightRefusal() *cloud.Error {
	return &cloud.Error{Code: cloud.CodeResourceExhausted, Reason: reasonQueryInFlight,
		Message: "a query from you is already running on this environment; wait for it to finish"}
}

// recordWaits answers every wait at once and returns the waits asked for.
func recordWaits(t *testing.T) *[]time.Duration {
	t.Helper()
	waits := &[]time.Duration{}
	prev := dbQueryInFlightAfter
	dbQueryInFlightAfter = func(wait time.Duration) <-chan time.Time {
		*waits = append(*waits, wait)
		ready := make(chan time.Time, 1)
		ready <- time.Time{}
		return ready
	}
	t.Cleanup(func() { dbQueryInFlightAfter = prev })
	return waits
}

func TestDBQueryHostedRetriesWhileAnotherQueryRuns(t *testing.T) {
	waits := recordWaits(t)
	caller := &busyCaller{refusals: 2, refusal: inFlightRefusal()}
	var progress strings.Builder
	res, _, _, err := queryDatabaseHosted(context.Background(), caller, "env-prod-1",
		dbQueryOptions{env: "prod", progress: &progress}, "select 1")
	if err != nil {
		t.Fatal(err)
	}
	if caller.calls != 3 || res.RowCount != 2 || len(*waits) != 2 {
		t.Fatalf("calls %d, rows %d, waits %v", caller.calls, res.RowCount, *waits)
	}
	if got := progress.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "another query of yours is running") {
		t.Fatalf("progress = %q, want one line", got)
	}
}

func TestDBQueryHostedGivesTheInFlightRefusalBackAfterAboutTenSeconds(t *testing.T) {
	waits := recordWaits(t)
	caller := &busyCaller{refusals: 1 << 30, refusal: inFlightRefusal()}
	var progress strings.Builder
	_, _, _, err := queryDatabaseHosted(context.Background(), caller, "env-prod-1",
		dbQueryOptions{env: "prod", progress: &progress}, "select 1")
	var failure dbQueryCloudFailure
	if !errors.As(err, &failure) || failure.ExitCode() != exitUndetermined || dbQueryErrorReason(err) != reasonQueryInFlight {
		t.Fatalf("err = %v, want exit %d with reason %s", err, exitUndetermined, reasonQueryInFlight)
	}
	// The error is the control plane's own; forge's sentence is on stderr.
	if err.Error() != inFlightRefusal().Message {
		t.Fatalf("message = %q", err.Error())
	}
	if got := progress.String(); strings.Count(got, "\n") != 2 || !strings.Contains(got, "was still running after forge retried") {
		t.Fatalf("progress = %q, want the waiting line and the closing one", got)
	}
	var total time.Duration
	for i, wait := range *waits {
		base := dbQueryInFlightWaits[i]
		if wait < base*8/10 || wait > base*12/10 {
			t.Fatalf("wait %d = %s, want within a fifth of %s", i, wait, base)
		}
		total += wait
	}
	if caller.calls != len(dbQueryInFlightWaits)+1 || total < 8*time.Second || total > 12*time.Second {
		t.Fatalf("calls %d, waited %s", caller.calls, total)
	}
}

// Only the in-flight refusal is repeated: its reason under its own code.
func TestDBQueryHostedRepeatsNoOtherRefusal(t *testing.T) {
	waits := recordWaits(t)
	for _, refusal := range []*cloud.Error{
		{Code: cloud.CodeResourceExhausted, Reason: "rate_limited", Message: "slow down"},
		{Code: cloud.CodePermissionDenied, Message: "you do not hold the db:query grant"},
		{Code: cloud.CodeDeadlineExceeded, Reason: "statement_timeout", Message: "the statement timed out"},
		{Code: cloud.CodeUnavailable, Reason: reasonQueryInFlight, Message: "another code"},
	} {
		caller := &busyCaller{refusals: 1 << 30, refusal: refusal}
		_, _, _, err := queryDatabaseHosted(context.Background(), caller, "env-prod-1",
			dbQueryOptions{env: "prod"}, "select 1")
		if err == nil || caller.calls != 1 || len(*waits) != 0 {
			t.Fatalf("%s/%s: calls %d, waits %v, err %v", refusal.Code, refusal.Reason, caller.calls, *waits, err)
		}
	}
}

func TestDBQueryHostedStopsWaitingWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	prev := dbQueryInFlightAfter
	dbQueryInFlightAfter = func(time.Duration) <-chan time.Time {
		cancel()
		return nil // never fires: only the cancellation ends the wait
	}
	t.Cleanup(func() { dbQueryInFlightAfter = prev })
	caller := &busyCaller{refusals: 1 << 30, refusal: inFlightRefusal()}
	_, _, _, err := queryDatabaseHosted(ctx, caller, "env-prod-1", dbQueryOptions{env: "prod"}, "select 1")
	if caller.calls != 1 || dbQueryErrorReason(err) != reasonQueryInFlight {
		t.Fatalf("calls %d, err %v", caller.calls, err)
	}
}

func TestDBQueryHostedDoesNotWaitPastTheCallersDeadline(t *testing.T) {
	waits := recordWaits(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	caller := &busyCaller{refusals: 1 << 30, refusal: inFlightRefusal()}
	_, _, _, err := queryDatabaseHosted(ctx, caller, "env-prod-1", dbQueryOptions{env: "prod"}, "select 1")
	if caller.calls != 1 || len(*waits) != 0 || dbQueryErrorReason(err) != reasonQueryInFlight {
		t.Fatalf("calls %d, waits %v, err %v", caller.calls, *waits, err)
	}
}
