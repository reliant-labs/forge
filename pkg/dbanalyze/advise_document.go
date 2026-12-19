package dbanalyze

import "time"

// AdviseReport is what an advisor document (summary.kind "advise") adds to
// forge.db-analyze/v1: the snapshot its findings judge, the counter window
// the runtime rules read, and the findings the database's advisor accepted.
// `forge db advise` writes it, and so will a sampler that stores the
// document of each snapshot it takes.
type AdviseReport struct {
	// Database is the database the snapshot was read from.
	Database string `json:"database"`
	// TakenAt is the server's clock when the snapshot was read.
	TakenAt          time.Time `json:"taken_at"`
	ServerVersionNum int       `json:"server_version_num"`
	// StatsReset is when the database's statistics counters were last reset.
	StatsReset *time.Time `json:"stats_reset,omitempty"`
	// BaselineTakenAt is when the baseline snapshot given was taken, absent
	// for none.
	BaselineTakenAt *time.Time `json:"baseline_taken_at,omitempty"`
	// BaselineIgnored says why the baseline given was not used: another
	// database's, or not taken before the snapshot.
	BaselineIgnored string `json:"baseline_ignored,omitempty"`
	// WindowStart is where the runtime rules' counter window starts: the
	// baseline, else the counters' last reset when that is later or there
	// is no baseline. Absent when there is no window, and unused-index and
	// large-seqscan then report nothing.
	WindowStart *time.Time `json:"window_start,omitempty"`
	// Tables, Indexes and Statements count what the snapshot holds.
	Tables     int `json:"tables"`
	Indexes    int `json:"indexes"`
	Statements int `json:"statements"`
	// StatementsNote is the snapshot's: why it holds no pg_stat_statements
	// entries, or that some statements' text is hidden from the role.
	StatementsNote string `json:"statements_note,omitempty"`
	// Accepted are the findings the database's advisor accepts on purpose
	// (an ignore entry); they are not in Document.Findings and gate
	// nothing.
	Accepted []AcceptedFinding `json:"accepted"`
}

// AcceptedFinding is a finding an advisor ignore entry accepted, and the
// entry.
type AcceptedFinding struct {
	Finding
	AcceptedBy AdviseAcceptance `json:"accepted_by"`
}

// AdviseAcceptance is the ignore entry (forge.DatabaseAdvisorIgnore) that
// accepted a finding.
type AdviseAcceptance struct {
	Rule     string `json:"rule"`
	Relation string `json:"relation"`
	Reason   string `json:"reason"`
	Until    string `json:"until,omitempty"`
}

// NewAdviseReport describes snap, judged against baseline (nil for none),
// with no accepted findings yet.
func NewAdviseReport(snap, baseline *StatsSnapshot) *AdviseReport {
	r := &AdviseReport{Accepted: []AcceptedFinding{}}
	if snap == nil {
		return r
	}
	r.Database, r.TakenAt, r.ServerVersionNum = snap.Database, snap.TakenAt, snap.ServerVersionNum
	r.StatsReset, r.StatementsNote = snap.StatsReset, snap.StatementsNote
	r.Tables, r.Indexes, r.Statements = len(snap.Tables), len(snap.Indexes), len(snap.Statements)
	if baseline != nil {
		at := baseline.TakenAt
		r.BaselineTakenAt = &at
		switch {
		case baseline.Database != snap.Database:
			r.BaselineIgnored = "the baseline is of database " + baseline.Database + ", not " + snap.Database
		case !baseline.TakenAt.Before(snap.TakenAt):
			r.BaselineIgnored = "the baseline was not taken before the snapshot"
		}
	}
	if start, ok := AdviseWindow(snap, baseline); ok {
		r.WindowStart = &start
	}
	return r
}

// AdviseWindow is where the counter window Advise judges snap's runtime
// rules over starts, given baseline (nil for none): ok is false when there
// is none (no usable baseline and no known reset).
func AdviseWindow(snap, baseline *StatsSnapshot) (start time.Time, ok bool) {
	if snap == nil {
		return time.Time{}, false
	}
	a := &adviser{snap: snap, opts: AdviseOptions{Baseline: baseline}}
	w, ok := a.window()
	if !ok {
		return time.Time{}, false
	}
	return w.start, true
}
