package releasehealth

// Release health of a mobile app's build (forge.ClientApp, `forge obs check
// --client`).
//
// A server release is judged by a window before and after its promotion. An
// app build has no promotion: a store rollout reaches its users over days,
// and the old build keeps running beside it. So a build is judged by its own
// adoption cohort — every session that ran it in the range — against the
// app's policy (ClientPolicy) and against the build before it:
//
//   - crash_free_sessions: the share of its sessions with no crash is below
//     CrashFreeSessionsMin;
//   - crash_free_users: the share of its users with no crash is below
//     CrashFreeUsersMin (when set and the telemetry names users);
//   - crash_free_exits: with no session telemetry, MetricKit's share of exits
//     that were no crash is below CrashFreeSessionsMin;
//   - crash_free_drop: its crash-free rate is more than MaxDrop below the
//     previous build's, when both have MinSessions.
//
// Too few sessions is INCONCLUSIVE with ReasonLowAdoption, which unlike a
// server's low_traffic is NOT final: adoption grows, and a later check reads
// more of it. No session telemetry and no MetricKit exits at all is
// ReasonNoClientTelemetry.

import "fmt"

// The client check's finding codes. They are not release.HealthFindings: a
// release's recorded fail_on never names them, and every one fails the build.
const (
	ClientCrashFreeSessions = "crash_free_sessions"
	ClientCrashFreeUsers    = "crash_free_users"
	ClientCrashFreeExits    = "crash_free_exits"
	ClientCrashFreeDrop     = "crash_free_drop"
)

// ClientFindings is every client finding code, in a stable order.
var ClientFindings = []string{ClientCrashFreeSessions, ClientCrashFreeUsers, ClientCrashFreeExits, ClientCrashFreeDrop}

// Why a client check is INCONCLUSIVE.
const (
	// ReasonLowAdoption: the build has fewer than MinSessions sessions (or
	// MetricKit exits) in the range. Check again later: adoption grows.
	ReasonLowAdoption = "low_adoption"
	// ReasonNoClientTelemetry: the app sent no session telemetry and no
	// MetricKit exits for the build: nothing to judge it by.
	ReasonNoClientTelemetry = "no_client_telemetry"
	// ReasonBuildNotSeen: the build asked for has no telemetry in the range.
	ReasonBuildNotSeen = "build_not_seen"
)

// ClientPolicy is a forge.ClientApp's release_health.
type ClientPolicy struct {
	// CrashFreeSessionsMin is the lowest crash-free session rate a build may
	// have (also the bar for crash-free exits). Default 0.99.
	CrashFreeSessionsMin float64 `json:"crash_free_sessions_min"`
	// CrashFreeUsersMin is the lowest crash-free user rate; 0 judges none.
	CrashFreeUsersMin float64 `json:"crash_free_users_min"`
	// MinSessions is how many sessions (or exits) a build needs to be
	// judged, and the previous build to be compared with. Default 100.
	MinSessions int `json:"min_sessions"`
	// MaxDrop is how far, as a fraction, a build's crash-free rate may fall
	// below the previous build's. Default 0.01 (one point); 0 compares none.
	MaxDrop float64 `json:"max_drop"`
}

// DefaultClientPolicy is a forge.ClientApp's release_health when it declares
// none: the KCL schema's defaults.
func DefaultClientPolicy() ClientPolicy {
	return ClientPolicy{CrashFreeSessionsMin: 0.99, MinSessions: 100, MaxDrop: 0.01}
}

// Validate refuses a policy no build could be judged by.
func (p ClientPolicy) Validate() error {
	for name, v := range map[string]float64{"crash_free_sessions_min": p.CrashFreeSessionsMin, "crash_free_users_min": p.CrashFreeUsersMin, "max_drop": p.MaxDrop} {
		if v < 0 || v > 1 {
			return fmt.Errorf("%s %v must be a fraction from 0 to 1", name, v)
		}
	}
	if p.MinSessions < 1 {
		return fmt.Errorf("min_sessions %d must be at least 1", p.MinSessions)
	}
	return nil
}

// ClientFigures are one build's counts (pkg/obsquery's ClientBuild).
type ClientFigures struct {
	Build, Version            string
	Sessions, CrashedSessions uint64
	Users, CrashedUsers       uint64
	Exits, CrashExits         float64
}

// crashFree is the build's crash-free rate and the count it is over: from
// sessions when it has any, else from MetricKit's exits. source names which.
func (f ClientFigures) crashFree() (rate, over float64, source string) {
	if f.Sessions > 0 {
		return 1 - min(float64(f.CrashedSessions), float64(f.Sessions))/float64(f.Sessions), float64(f.Sessions), "sessions"
	}
	if f.Exits > 0 {
		return 1 - min(f.CrashExits, f.Exits)/f.Exits, f.Exits, "exits"
	}
	return 0, 0, ""
}

// ClientReport is a judged build.
type ClientReport struct {
	Verdict Verdict `json:"verdict"`
	// ReasonCode and Reason say why the verdict is INCONCLUSIVE.
	ReasonCode string    `json:"reason_code,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	Findings   []Finding `json:"findings"`
}

// JudgeClient judges build against p, and against previous (the build before
// it; nil when there is none).
func JudgeClient(p ClientPolicy, build ClientFigures, previous *ClientFigures) ClientReport {
	r := ClientReport{Findings: []Finding{}}
	rate, over, source := build.crashFree()
	switch {
	case source == "":
		r.Verdict, r.ReasonCode = Inconclusive, ReasonNoClientTelemetry
		r.Reason = fmt.Sprintf("build %s sent no session telemetry (session.id) and no MetricKit exits: nothing to judge it by", build.Build)
		return r
	case over < float64(p.MinSessions):
		r.Verdict, r.ReasonCode = Inconclusive, ReasonLowAdoption
		r.Reason = fmt.Sprintf("build %s has %.0f %s, below min_sessions %d: check again as adoption grows", build.Build, over, source, p.MinSessions)
		return r
	}
	fail := func(code string, value, threshold float64, msg string) {
		r.Findings = append(r.Findings, Finding{Code: code, Ref: build.Build, Value: value, Threshold: threshold, Policy: PolicyFail, Message: msg})
	}
	if source == "sessions" && rate < p.CrashFreeSessionsMin {
		fail(ClientCrashFreeSessions, rate, p.CrashFreeSessionsMin, fmt.Sprintf("build %s: %s of %d sessions were crash-free, below %s",
			build.Build, clientPct(rate), build.Sessions, clientPct(p.CrashFreeSessionsMin)))
	}
	if source == "exits" && rate < p.CrashFreeSessionsMin {
		fail(ClientCrashFreeExits, rate, p.CrashFreeSessionsMin, fmt.Sprintf("build %s: %s of %.0f MetricKit exits were no crash, below %s",
			build.Build, clientPct(rate), build.Exits, clientPct(p.CrashFreeSessionsMin)))
	}
	if p.CrashFreeUsersMin > 0 && build.Users >= uint64(p.MinSessions) {
		users := 1 - min(float64(build.CrashedUsers), float64(build.Users))/float64(build.Users)
		if users < p.CrashFreeUsersMin {
			fail(ClientCrashFreeUsers, users, p.CrashFreeUsersMin, fmt.Sprintf("build %s: %s of %d users were crash-free, below %s",
				build.Build, clientPct(users), build.Users, clientPct(p.CrashFreeUsersMin)))
		}
	}
	if previous != nil && p.MaxDrop > 0 {
		prev, prevOver, prevSource := previous.crashFree()
		if prevSource == source && prevOver >= float64(p.MinSessions) && prev-rate > p.MaxDrop {
			fail(ClientCrashFreeDrop, prev-rate, p.MaxDrop, fmt.Sprintf("build %s: crash-free %s fell from %s (build %s) to %s, more than %s",
				build.Build, source, clientPct(prev), previous.Build, clientPct(rate), clientPct(p.MaxDrop)))
		}
	}
	r.Verdict = Pass
	if len(r.Findings) > 0 {
		r.Verdict = Fail
	}
	return r
}

func clientPct(f float64) string { return fmt.Sprintf("%.2f%%", f*100) }
