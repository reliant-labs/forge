package deploytarget

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// statusReadings serves one GetStatus body per call (the last repeats).
type statusReadings []string

func (s *statusReadings) Call(_ context.Context, _ string, _, out any) error {
	body := (*s)[0]
	if len(*s) > 1 {
		*s = (*s)[1:]
	}
	return jsonInto(body, out)
}

// identityPendingAt is a first deploy's api reporting the identity secret the
// platform has not minted yet, as observed at observedAt ("" sends none).
func identityPendingAt(observedAt string) string {
	at := ""
	if observedAt != "" {
		at = fmt.Sprintf(`,"observedAt":%q`, observedAt)
	}
	return `{"deployments":[{"deployment":{"id":"dep-api","name":"api","observed":{"state":"DEPLOY_OBSERVED_STATE_DEGRADED",` +
		`"lastError":"ManagedSecretFailed: env var JWT_AUDIENCE: tenantsecret: not found: RELIANT_IDENTITY_IDENTITY_AUDIENCE"}}` + at + `}]}`
}

// firstDeployTicks runs firstDeployFailure once per reading, the clock moving
// by step each tick, and returns the error of the first tick that has one.
func firstDeployTicks(t *testing.T, readings []string, step time.Duration) *FirstDeployFailedError {
	t.Helper()
	p := HostedProvider{FirstDeployFailureGrace: 2 * time.Minute}
	c := statusReadings(readings)
	var progress applyProgress
	now := time.Date(2026, 12, 11, 7, 36, 42, 0, time.UTC)
	plan := []hostedPlanItem{{Name: "api"}}
	var ferr *FirstDeployFailedError
	_ = captureStdout(t, func() {
		for range readings {
			if ferr = p.firstDeployFailure(context.Background(), &c, "env-1", bundleApplyState{known: true}, plan, &progress, now); ferr != nil {
				return
			}
			now = now.Add(step)
		}
	})
	return ferr
}

// The canary's red (forge#2827): the platform observed the workload failing
// once and did not look again for longer than the grace, while the identity
// secrets landed and the release started. A reading the platform has not
// refreshed is not the failure persisting.
func TestFirstDeployFailureIsNotPersistentOnAReadingThePlatformHasNotRefreshed(t *testing.T) {
	stale := identityPendingAt("2026-12-11T07:36:30Z")
	if ferr := firstDeployTicks(t, []string{stale, stale, stale, stale}, time.Minute); ferr != nil {
		t.Fatalf("failed after 3m of one stale observation: %v", ferr)
	}
}

// A failure the platform re-observed a whole grace after first reporting it is
// persistent, however soon this process asked.
func TestFirstDeployFailureIsPersistentOnceThePlatformReobservesIt(t *testing.T) {
	readings := []string{identityPendingAt("2026-12-11T07:36:30Z"), identityPendingAt("2026-12-11T07:38:30Z")}
	ferr := firstDeployTicks(t, readings, 3*time.Second)
	if ferr == nil || ferr.Failures["api"] == "" {
		t.Fatalf("err = %v, want api's failure once the platform saw it 2m apart", ferr)
	}
}

// A re-observation inside the grace is not yet persistent.
func TestFirstDeployFailureWaitsOutTheGraceOnThePlatformsClock(t *testing.T) {
	readings := []string{identityPendingAt("2026-12-11T07:36:30Z"), identityPendingAt("2026-12-11T07:37:30Z")}
	if ferr := firstDeployTicks(t, readings, 5*time.Minute); ferr != nil {
		t.Fatalf("failed on readings 1m apart: %v", ferr)
	}
}

// A control plane that sends no observedAt is judged on this process's clock,
// as before.
func TestFirstDeployFailureWithoutObservedAtUsesTheWallClock(t *testing.T) {
	r := identityPendingAt("")
	if ferr := firstDeployTicks(t, []string{r, r, r}, time.Minute); ferr == nil {
		t.Fatal("no failure after 2m of readings with no observedAt")
	}
}
