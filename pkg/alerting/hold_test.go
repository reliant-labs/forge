// Copyright (c) 2025 Reliant Labs

package alerting

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func holdHarness(t *testing.T, hold time.Duration) *harness {
	t.Helper()
	h := newHarness(t, Limits{})
	h.ev.hold = hold
	h.q.rows["org-a"] = []Row{{"service": "api"}}
	return h
}

func TestFiringValidForIsNeverShorterThanThreeIntervals(t *testing.T) {
	for _, tc := range []struct{ interval, hold, want time.Duration }{
		{time.Minute, 0, 3 * time.Minute},
		{time.Minute, time.Hour, time.Hour},
		{30 * time.Minute, time.Hour, 90 * time.Minute},
	} {
		if got := FiringValidFor(tc.interval, tc.hold); got != tc.want {
			t.Errorf("FiringValidFor(%s, %s) = %s, want %s", tc.interval, tc.hold, got, tc.want)
		}
		h := holdHarness(t, tc.hold)
		r := evalRule()
		r.Interval = tc.interval
		if _, err := h.ev.EvaluateRule(context.Background(), r, nil); err != nil {
			t.Fatal(err)
		}
		if got := h.n.all()[0].EndsAt.Sub(t0); got != tc.want {
			t.Errorf("interval %s, hold %s: posted for %s, want %s", tc.interval, tc.hold, got, tc.want)
		}
	}
}

// An end still ahead on Alertmanager's clock would lose to the hold, and one
// before the alert's start is refused.
func TestAnEndIsDatedBackWithAHold(t *testing.T) {
	for _, tc := range []struct{ hold, after, want time.Duration }{
		{0, time.Minute, time.Minute},
		{time.Hour, time.Minute, time.Minute - endMargin},
		{time.Hour, time.Second, 0},
	} {
		h := holdHarness(t, tc.hold)
		st, err := h.ev.EvaluateRule(context.Background(), evalRule(), nil)
		if err != nil {
			t.Fatal(err)
		}
		h.now = t0.Add(tc.after)
		if _, err := h.ev.Retire(context.Background(), evalRule().RuleKey, st, time.Minute); err != nil {
			t.Fatal(err)
		}
		if got := h.n.all()[1].EndsAt.Sub(t0); got != tc.want {
			t.Errorf("hold %s, over after %s: ended at +%s, want +%s", tc.hold, tc.after, got, tc.want)
		}
	}
}

// partialNotifier reaches one replica of two.
type partialNotifier struct{ fakeNotifier }

func (p *partialNotifier) Notify(ctx context.Context, a []Alert) error {
	_ = p.fakeNotifier.Notify(ctx, a)
	return &PartialDeliveryError{Accepted: 1, Replicas: 2, Err: errors.New("down")}
}

// A replica that missed an end can keep the last firing post for its full
// validity, even without a hold, so the end is posted until then.
func TestAnEndOneReplicaMissedIsSentUntilFiringValidityIsOver(t *testing.T) {
	for _, hold := range []time.Duration{0, time.Minute, time.Hour} {
		h := holdHarness(t, hold)
		n := &partialNotifier{}
		h.ev.notifier = n
		r := evalRule()
		st, err := h.ev.EvaluateRule(context.Background(), r, nil)
		if err != nil {
			t.Fatal(err)
		}
		h.now = t0.Add(time.Minute)
		if st, err = h.ev.Retire(context.Background(), r.RuleKey, st, time.Minute); err != nil {
			t.Fatal(err)
		}
		if st[0].ResolveSent {
			t.Fatalf("hold %s: partially delivered end recorded as delivered", hold)
		}
		deadline := h.now.Add(FiringValidFor(time.Minute, hold))
		h.now = deadline.Add(-time.Nanosecond)
		if st, err = h.ev.Retire(context.Background(), r.RuleKey, st, time.Minute); err != nil || st[0].ResolveSent {
			t.Fatalf("end no longer owed before firing validity expires: %+v, %v", st, err)
		}
		h.now = deadline
		if st, err = h.ev.Retire(context.Background(), r.RuleKey, st, time.Minute); err != nil || !st[0].ResolveSent {
			t.Fatalf("still owed after firing validity expires: %+v, %v", st, err)
		}
		if got := len(n.all()); got != 4 {
			t.Fatalf("posted %d times, want the alert and its end three times", got)
		}
	}
}

func TestPartialResolutionRetriesWithHoldShorterThanThreeIntervals(t *testing.T) {
	h := holdHarness(t, time.Minute)
	r := evalRule()
	r.Interval = 30 * time.Minute
	ctx := context.Background()
	st, err := h.ev.EvaluateRule(ctx, r, nil)
	if err != nil {
		t.Fatal(err)
	}
	h.q.rows["org-a"] = nil
	h.now = t0.Add(r.Interval)
	st, err = h.ev.EvaluateRule(ctx, r, st)
	if err != nil || len(st) != 1 || st[0].State != StateFiring {
		t.Fatalf("first empty evaluation: %+v, %v", st, err)
	}
	firingDeadline := h.n.all()[1].EndsAt
	n := &partialNotifier{}
	h.ev.notifier = n
	for _, elapsed := range []time.Duration{2 * r.Interval, 3 * r.Interval} {
		h.now = t0.Add(elapsed)
		st, err = h.ev.EvaluateRule(ctx, r, st)
		if err != nil || len(st) != 1 || st[0].State != StateResolved || st[0].ResolveSent {
			t.Fatalf("at +%s: end must remain owed: %+v, %v", elapsed, st, err)
		}
	}
	if got := len(n.all()); got != 2 {
		t.Fatalf("posted %d resolutions, want 2", got)
	}
	// The missed replica recovers while its last firing post is still valid.
	h.now = t0.Add(3*r.Interval + time.Minute)
	if !h.now.Before(firingDeadline) {
		t.Fatal("setup: missed firing post already expired")
	}
	h.ev.notifier = h.n
	st, err = h.ev.EvaluateRule(ctx, r, st)
	if err != nil || len(st) != 1 || !st[0].ResolveSent {
		t.Fatalf("recovered replica must receive the end: %+v, %v", st, err)
	}
	if got := h.n.all(); len(got) != 3 || !got[2].EndsAt.Before(h.now) {
		t.Fatalf("want firing posts and the retried end, got %+v", got)
	}
}

func TestNotifierReportsAPartialDelivery(t *testing.T) {
	answer := func(code int) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	up, down := answer(200), answer(503)
	post := func(report bool, urls ...string) error {
		n := NewAlertmanagerNotifier(nil, urls...)
		n.ReportPartial = report
		return n.Notify(context.Background(), []Alert{{Labels: map[string]string{"alertname": "a"}, StartsAt: t0}})
	}
	var partial *PartialDeliveryError
	if err := post(true, up, down); !errors.As(err, &partial) || partial.Accepted != 1 || partial.Replicas != 2 {
		t.Errorf("one of two accepted: %v", err)
	}
	if err := post(false, up, down); err != nil {
		t.Errorf("not asked to report it: %v", err)
	}
	if err := post(true, up, up); err != nil {
		t.Errorf("both accepted: %v", err)
	}
	if err := post(true, down, down); err == nil || errors.As(err, &partial) {
		t.Errorf("none accepted: %v", err)
	}
}

// The cap's alert is posted once per interval, also while a replica is down;
// only a post nobody took is tried again at the next tick.
func TestOverCapAlertOneReplicaMissedIsNotPostedEveryTick(t *testing.T) {
	h := holdHarness(t, time.Hour)
	partial, down := &partialNotifier{}, &fakeNotifier{err: errors.New("down")}
	over := []Overflow{{Env: "prod", Configured: 2, Cap: 1, Dropped: []Rule{evalRule()}}}
	for _, tc := range []struct {
		n      Notifier
		posted bool
	}{{partial, true}, {down, false}} {
		s := newSched(t, h, &fakeRules{}, 1, nil)
		s.d.Notifier = tc.n
		st := &ownerState{}
		s.reportOverflow(context.Background(), slog.New(slog.DiscardHandler), "org-a", st, over)
		s.reportOverflow(context.Background(), slog.New(slog.DiscardHandler), "org-a", st, over)
		if got := !st.overCap["prod"].postedAt.IsZero(); got != tc.posted {
			t.Errorf("%T: counted as posted = %v, want %v", tc.n, got, tc.posted)
		}
	}
	if got := len(partial.all()); got != 1 {
		t.Errorf("one replica of two down: posted %d times in two ticks, want once", got)
	}
}

// A rule past the cap ends at the receiver when it would have without a hold,
// once, and keeps its state; the cap's own alert never gets the hold.
func TestARuleDroppedByTheCapDoesNotKeepTheHold(t *testing.T) {
	h := holdHarness(t, time.Hour)
	r := evalRule()
	st := &ownerState{instances: map[RuleKey][]Instance{}}
	after, err := h.ev.EvaluateRule(context.Background(), r, nil)
	if err != nil {
		t.Fatal(err)
	}
	st.instances[r.RuleKey] = after
	s := newSched(t, h, &fakeRules{}, 1, nil)
	over := []Overflow{{Env: r.Env, Configured: 2, Cap: 1, Dropped: []Rule{r}}}
	at := func(d time.Duration, over []Overflow) int {
		h.now = t0.Add(d)
		s.endDropped(context.Background(), st, over, h.now)
		return len(h.n.all()) - 1
	}
	if at(0, over) != 0 || at(3*time.Minute-time.Second, over) != 0 {
		t.Fatal("ended before three intervals were over")
	}
	h.n.err = errors.New("down")
	if at(3*time.Minute, over) != 0 {
		t.Fatal("setup: nothing is delivered while the receiver is down")
	}
	h.n.err = nil
	if at(4*time.Minute, over) != 1 || at(5*time.Minute, over) != 1 {
		t.Fatalf("want one end, sent again after a failure; got %+v", h.n.all())
	}
	if end := h.n.all()[1]; !end.EndsAt.Equal(t0.Add(4*time.Minute-endMargin)) || st.instances[r.RuleKey][0].State != StateFiring {
		t.Fatalf("end = %+v, state = %+v", end, st.instances[r.RuleKey])
	}
	at(6*time.Minute, nil) // back under the cap
	if at(7*time.Minute, over) != 1 || at(10*time.Minute, over) != 2 {
		t.Fatal("a rule dropped again starts its three intervals again")
	}
	if a := overCapAlert(r.Owner, over[0], []string{r.Name}, t0, time.Minute); !a.EndsAt.Equal(t0.Add(3 * time.Minute)) {
		t.Fatalf("AlertRulesOverCap ends %s after its post, want three intervals", a.EndsAt.Sub(t0))
	}
}

// An end that was never delivered is owed for a rule the cap drops, too.
func TestAnUndeliveredEndOfADroppedRuleIsSent(t *testing.T) {
	for _, sent := range []bool{false, true} {
		h := holdHarness(t, time.Hour)
		h.now = t0.Add(time.Minute)
		in := Instance{RuleKey: evalRule().RuleKey, State: StateResolved, FiringAt: t0, ResolvedAt: h.now, ResolveSent: sent}
		if !h.ev.endUnevaluated(context.Background(), evalRule(), []Instance{in}) || (len(h.n.all()) == 1) == sent {
			t.Errorf("end delivered before = %v: posted %+v", sent, h.n.all())
		}
	}
}

// Every rule of an owner can vanish with it. Its stored alerts still name it, so
// they are ended.
func TestADeletedOwnersAlertIsEnded(t *testing.T) {
	h := newHarness(t, Limits{MinInterval: time.Millisecond})
	h.ev.hold = time.Hour
	h.q.rows["org-a"] = []Row{{"s": "a"}}
	rules := &fakeRules{}
	rules.set("org-a", ruleFor("org-a", "r"))
	st, err := h.ev.EvaluateRule(context.Background(), ruleFor("org-a", "r"), nil)
	if err != nil || len(st) != 1 {
		t.Fatalf("setup: %+v, %v", st, err)
	}
	rules.set("org-a")
	h.now = t0.Add(time.Minute)
	newSched(t, h, rules, 1, nil).tick(context.Background(), 0, map[string]*ownerState{})
	if got := h.n.all(); len(got) != 2 || got[1].EndsAt.After(h.now) {
		t.Fatalf("sent %+v, want the alert and its end", got)
	}
}
