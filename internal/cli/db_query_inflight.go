package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"time"

	"github.com/reliant-labs/forge/internal/cloud"
)

// The control plane runs one query per person and environment at a time, and
// refuses a second one before it runs anything. Agents share their person's
// sign-in, so a query often meets one that is about to end: forge waits for it
// a few times, about 10 seconds in all, and then gives the refusal back as it
// came.
const reasonQueryInFlight = "query_in_flight"

// dbQueryInFlightWaits are the waits before each retry, each made up to a
// fifth shorter or longer so that refused callers do not come back together.
// Variables so a test need not wait.
var (
	dbQueryInFlightWaits = []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 3 * time.Second, 3500 * time.Millisecond}
	dbQueryInFlightAfter = time.After
)

// inFlightCaller is a dbQueryCaller that retries the in-flight refusal, and
// no other answer. What it says goes to progress (stderr): the error and the
// JSON document stay the control plane's. The waits are spent once over all its
// calls, so a database that is also waking does not start them again.
type inFlightCaller struct {
	caller   dbQueryCaller
	progress io.Writer
	retries  int
}

func (c *inFlightCaller) Call(ctx context.Context, procedure string, body, out any) error {
	for {
		err := c.caller.Call(ctx, procedure, body, out)
		var ce *cloud.Error
		if !errors.As(err, &ce) || ce.Code != cloud.CodeResourceExhausted || ce.Reason != reasonQueryInFlight {
			return err
		}
		if c.retries >= len(dbQueryInFlightWaits) {
			c.say("another query of yours was still running after forge retried")
			return err
		}
		wait := time.Duration(float64(dbQueryInFlightWaits[c.retries]) * (0.8 + 0.4*rand.Float64()))
		// A wait that outlives the caller's deadline buys no retry.
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= wait {
			return err
		}
		if c.retries == 0 {
			c.say("another query of yours is running on this environment; retrying for about 10s…")
		}
		select {
		case <-ctx.Done():
			return err
		case <-dbQueryInFlightAfter(wait):
		}
		c.retries++
	}
}

func (c *inFlightCaller) say(line string) {
	if c.progress != nil {
		fmt.Fprintln(c.progress, line)
	}
}
