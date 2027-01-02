package config

import "testing"

// observability.forensics defaults on; only an explicit false turns the
// generated forensics capture off. forensics_requests: false turns off the
// requests of failed rpcs alone, and never turns on what forensics: false
// turned off.
func TestObservabilityForensics(t *testing.T) {
	for block, want := range map[string]struct{ components, requests bool }{
		"":                          {true, true},
		"log_level: info":           {true, true},
		"forensics: true":           {true, true},
		"forensics: false":          {false, false},
		"forensics_requests: true":  {true, true},
		"forensics_requests: false": {true, false},
		"forensics: true, forensics_requests: true":   {true, true},
		"forensics: true, forensics_requests: false":  {true, false},
		"forensics: false, forensics_requests: true":  {false, false},
		"forensics: false, forensics_requests: false": {false, false},
	} {
		cfg, err := loadIn(t, "name: shop\nobservability: {"+block+"}\n")
		if err != nil {
			t.Fatalf("%q: %v", block, err)
		}
		if got := cfg.Observability.ForensicsEnabled(); got != want.components {
			t.Errorf("%q: ForensicsEnabled() = %v, want %v", block, got, want.components)
		}
		if got := cfg.Observability.ForensicsRequestsEnabled(); got != want.requests {
			t.Errorf("%q: ForensicsRequestsEnabled() = %v, want %v", block, got, want.requests)
		}
	}
	cfg, err := loadIn(t, "name: shop\n")
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Observability.ForensicsEnabled() || !cfg.Observability.ForensicsRequestsEnabled() {
		t.Error("a forge.yaml with no observability block must record both")
	}
}
