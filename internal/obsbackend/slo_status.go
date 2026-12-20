package obsbackend

import (
	"encoding/json"
	"time"
)

// SloStatusCounts is one recorded window's eligible and bad requests.
// The window ends at the status's ComputedAt.
type SloStatusCounts struct {
	// WindowSeconds is an int64, which proto3 JSON writes as a string.
	WindowSeconds json.Number `json:"windowSeconds"`
	Total         float64     `json:"total"`
	Bad           float64     `json:"bad"`
}

// SloStatus is one SLO and its recorded error budget in proto3 JSON.
// The definition is the one the env's running release declares.
type SloStatus struct {
	Key               string            `json:"key"`
	Workload          string            `json:"workload"`
	Name              string            `json:"name"`
	Service           string            `json:"service"`
	Kind              string            `json:"kind"`
	Target            float64           `json:"target"`
	WindowDays        int               `json:"windowDays"`
	LatencyThreshold  string            `json:"latencyThreshold"`
	Procedures        []string          `json:"procedures"`
	ExcludeProcedures []string          `json:"excludeProcedures"`
	MinRequests       int               `json:"minRequests"`
	State             string            `json:"state"`
	ComputedAt        *time.Time        `json:"computedAt"`
	Requests          float64           `json:"requests"`
	Bad               float64           `json:"bad"`
	SLI               *float64          `json:"sli"`
	BudgetRemaining   *float64          `json:"budgetRemaining"`
	BurnRate1h        *float64          `json:"burnRate1h"`
	BurnRate6h        *float64          `json:"burnRate6h"`
	BurningSeverities []string          `json:"burningSeverities"`
	Counts            []SloStatusCounts `json:"counts"`
	// Error is why the recorder's last pass could not judge the SLO; the
	// figures are then the previous pass's.
	Error    string `json:"error"`
	GateName string `json:"gateName"`
}

// SloStatusRelease is one release's share of an SLO's recorded window.
type SloStatusRelease struct {
	Version  string  `json:"version"`
	Requests float64 `json:"requests"`
	Bad      float64 `json:"bad"`
	BadShare float64 `json:"badShare"`
}

// SloStatusList is the recorded statuses returned by ListSloStatuses.
type SloStatusList struct {
	Slos            []SloStatus `json:"slos"`
	ErrorBudgetMode string      `json:"errorBudgetMode"`
	// Now is the server's clock, against which ComputedAt is fresh or
	// stale; nil from a server that did not say.
	Now *time.Time `json:"now"`
}

// SloStatusDetail is one recorded status returned by GetSloStatus.
type SloStatusDetail struct {
	Slo      SloStatus          `json:"slo"`
	Releases []SloStatusRelease `json:"releases"`
	Now      *time.Time         `json:"now"`
}
