package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"

	"github.com/reliant-labs/forge/internal/generator"
)

// npmRegistryLag is how far back a test's npm install resolves the public
// registry: a release published minutes before the run is in the packument
// before its tarball reaches every CDN edge, and npm 404s on it (vite 8.4.4,
// published 11:32:38Z, fetched 11:34:26Z), or names a dependency version not
// published yet (@babel/core 7.29.20 requires an unpublished @babel/helpers
// ^7.29.20). A botched publish can stay broken for hours, so the window is a
// day.
const npmRegistryLag = 24 * time.Hour

// npmOwnPublishMargin is how long after forge's own package was published a
// cutoff moved for it lands: room for clock skew between the registry's
// recorded time and the moment its tarball is served.
const npmOwnPublishMargin = time.Hour

// siteInstallNpmBefore is the npm_config_before a test installing a fresh
// site's dependencies sets. A day ago, unless a starter's own @reliantlabs
// range admits nothing that old: a forge release that raises the runtime
// range ships a starter requiring a runtime published hours earlier, and a
// flat day's cutoff then leaves npm no version at all (forge main red,
// control-plane#5237: ^0.14.6, published 03:44Z, under a cutoff a day back).
// Then the cutoff moves just past that runtime's publish, and no further.
func siteInstallNpmBefore(t *testing.T) string {
	t.Helper()
	cutoff := npmBeforeCutoff(time.Now(), siteStarterOwnRanges(t), npmViewVersionsTime, t.Logf)
	return cutoff.UTC().Format(time.RFC3339)
}

// siteStarterOwnRanges renders every site starter `project new --kind site`
// scaffolds and returns the @reliantlabs/* ranges their package.json
// declares, by package: the ranges a test's install must be able to resolve.
func siteStarterOwnRanges(t *testing.T) map[string][]string {
	t.Helper()
	own := map[string][]string{}
	for _, kind := range generator.SiteStarterKindNames() {
		fe, ok := generator.SiteStarterFrontend(kind, "web")
		if !ok {
			t.Fatalf("site starter kind %q is listed but not known", kind)
		}
		dir := t.TempDir()
		if err := generator.WriteSiteStarter(dir, "landing", fe); err != nil {
			t.Fatalf("render the %s site starter: %v", kind, err)
		}
		var manifest struct {
			Dependencies    map[string]string `json:"dependencies"`
			DevDependencies map[string]string `json:"devDependencies"`
		}
		if err := json.Unmarshal([]byte(readFile(t, filepath.Join(dir, "package.json"))), &manifest); err != nil {
			t.Fatalf("parse the %s site starter's package.json: %v", kind, err)
		}
		for _, deps := range []map[string]string{manifest.Dependencies, manifest.DevDependencies} {
			for pkg, rng := range deps {
				if strings.HasPrefix(pkg, "@reliantlabs/") {
					own[pkg] = append(own[pkg], rng)
				}
			}
		}
	}
	return own
}

// npmBeforeCutoff is now less npmRegistryLag, moved later only as far as
// every range in own needs to admit a version: to the publish time of the
// earliest-published version satisfying it, plus npmOwnPublishMargin, never
// past now. view returns `npm view <pkg> versions time --json`; a package it
// cannot fetch, or a range nothing satisfies, keeps the day's cutoff (the
// install then fails or passes on its own, as before), and so does a
// satisfying version with no recorded time, which npm's cutoff never skips
// (the e2e npm overlay serves this checkout's runtime undated).
func npmBeforeCutoff(now time.Time, own map[string][]string, view func(pkg string) ([]byte, error), logf func(string, ...any)) time.Time {
	cutoff := now.Add(-npmRegistryLag)
	for pkg, ranges := range own {
		out, err := view(pkg)
		if err != nil {
			logf("npm cutoff: cannot read %s's publish times, keeping %s: %v", pkg, cutoff.UTC().Format(time.RFC3339), err)
			continue
		}
		published, err := parseNpmVersionsTime(out)
		if err != nil {
			logf("npm cutoff: %s: %v", pkg, err)
			continue
		}
		for _, rng := range ranges {
			c, err := semver.NewConstraint(rng)
			if err != nil {
				logf("npm cutoff: %s range %q: %v", pkg, rng, err)
				continue
			}
			earliest, found, undated := time.Time{}, false, false
			for v, at := range published {
				sv, err := semver.NewVersion(v)
				if err != nil || !c.Check(sv) {
					continue
				}
				if at.IsZero() {
					undated = true
					break
				}
				if !found || at.Before(earliest) {
					earliest, found = at, true
				}
			}
			if undated || !found {
				continue
			}
			need := earliest.Add(npmOwnPublishMargin)
			if need.After(now) {
				need = now
			}
			if need.After(cutoff) {
				logf("npm cutoff: %s@%s was first satisfied at %s; resolving the registry as of %s",
					pkg, rng, earliest.UTC().Format(time.RFC3339), need.UTC().Format(time.RFC3339))
				cutoff = need
			}
		}
	}
	return cutoff
}

// parseNpmVersionsTime reads `npm view <pkg> versions time --json` into each
// version's publish time (zero when the time map does not record one).
func parseNpmVersionsTime(out []byte) (map[string]time.Time, error) {
	var doc struct {
		Versions json.RawMessage   `json:"versions"`
		Time     map[string]string `json:"time"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, fmt.Errorf("parse npm view output: %w", err)
	}
	// npm prints a field holding one value as that value, not a list.
	var versions []string
	if err := json.Unmarshal(doc.Versions, &versions); err != nil {
		var one string
		if err := json.Unmarshal(doc.Versions, &one); err != nil {
			return nil, fmt.Errorf("parse npm view versions %s: %w", doc.Versions, err)
		}
		versions = []string{one}
	}
	published := make(map[string]time.Time, len(versions))
	for _, v := range versions {
		at, _ := time.Parse(time.RFC3339, doc.Time[v])
		published[v] = at
	}
	return published, nil
}

// npmViewVersionsTime asks npm, through the caller's npm config (registry,
// scope routes, auth), for pkg's versions and publish times.
func npmViewVersionsTime(pkg string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "npm", "view", pkg, "versions", "time", "--json").Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, fmt.Errorf("npm view %s: %w: %s", pkg, err, ee.Stderr)
		}
		return nil, fmt.Errorf("npm view %s: %w", pkg, err)
	}
	return out, nil
}

func TestNpmBeforeCutoff(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	day := now.Add(-npmRegistryLag)
	const pkg = "@reliantlabs/forge-web-runtime"
	// The registry as `npm view` printed it for the red: 0.14.6, the only
	// version ^0.14.6 admits, published hours before the run.
	registry := `{
	  "versions": ["0.14.4", "0.14.5", "0.14.6", "0.15.0-rc.1"],
	  "time": {
	    "created": "2026-01-01T00:00:00.000Z",
	    "modified": "2026-12-16T03:44:45.000Z",
	    "0.14.4": "2026-12-10T22:44:10.510Z",
	    "0.14.5": "2026-12-12T15:55:24.345Z",
	    "0.14.6": "2026-12-16T03:44:44.392Z",
	    "0.15.0-rc.1": "2026-12-16T02:00:00.000Z"
	  }
	}`
	at := func(s string) time.Time {
		t.Helper()
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct {
		name   string
		own    map[string][]string
		view   string
		err    error
		cutoff time.Time
	}{
		{
			name:   "a runtime fresher than a day moves the cutoff just past its publish",
			own:    map[string][]string{pkg: {"^0.14.6"}},
			view:   registry,
			cutoff: at("2026-12-16T04:44:44.392Z"),
		},
		{
			name: "the earliest satisfying publish counts, not the newest",
			own:  map[string][]string{pkg: {"^0.14.5"}},
			view: registry,
			// 0.14.5 is older than a day: the day's cutoff already admits it.
			cutoff: day,
		},
		{
			name:   "an older range keeps the day's cutoff for third-party packages",
			own:    map[string][]string{pkg: {"^0.14.0"}},
			view:   registry,
			cutoff: day,
		},
		{
			name:   "the registry unreachable keeps the day's cutoff",
			own:    map[string][]string{pkg: {"^0.14.6"}},
			err:    errors.New("npm ERR! network request failed"),
			cutoff: day,
		},
		{
			name:   "a range nothing satisfies keeps the day's cutoff",
			own:    map[string][]string{pkg: {"^0.16.0"}},
			view:   registry,
			cutoff: day,
		},
		{
			name:   "an undated satisfying version is never skipped, so needs no move",
			own:    map[string][]string{pkg: {"^0.14.6"}},
			view:   `{"versions": ["0.14.6", "0.14.7"], "time": {"0.14.6": "2026-12-16T03:44:44.392Z"}}`,
			cutoff: day,
		},
		{
			name:   "a publish minutes old caps the cutoff at now",
			own:    map[string][]string{pkg: {"^0.14.6"}},
			view:   `{"versions": "0.14.6", "time": {"0.14.6": "2026-12-16T11:50:00.000Z"}}`,
			cutoff: now,
		},
		{
			name:   "a malformed answer keeps the day's cutoff",
			own:    map[string][]string{pkg: {"^0.14.6"}},
			view:   `npm ERR! code E404`,
			cutoff: day,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := func(got string) ([]byte, error) {
				if got != pkg {
					t.Errorf("viewed %q, want %q", got, pkg)
				}
				return []byte(tc.view), tc.err
			}
			if got := npmBeforeCutoff(now, tc.own, view, t.Logf); !got.Equal(tc.cutoff) {
				t.Errorf("cutoff = %s, want %s", got.UTC().Format(time.RFC3339Nano), tc.cutoff.UTC().Format(time.RFC3339Nano))
			}
		})
	}
}

// The latest-moving range among several packages and ranges sets the cutoff.
func TestNpmBeforeCutoffTakesTheLatestNeed(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	views := map[string]string{
		"@reliantlabs/a": `{"versions": ["1.0.0", "1.1.0"], "time": {"1.0.0": "2026-12-16T01:00:00Z", "1.1.0": "2026-12-16T05:00:00Z"}}`,
		"@reliantlabs/b": `{"versions": ["2.0.0"], "time": {"2.0.0": "2026-12-16T03:00:00Z"}}`,
	}
	own := map[string][]string{"@reliantlabs/a": {"^1.0.0", "^1.1.0"}, "@reliantlabs/b": {"^2.0.0"}}
	view := func(pkg string) ([]byte, error) { return []byte(views[pkg]), nil }
	if got, want := npmBeforeCutoff(now, own, view, t.Logf), time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("cutoff = %s, want %s", got, want)
	}
}

// The ranges come from the starters the tests scaffold, so a release that
// raises the runtime range moves the cutoff with no edit here.
func TestSiteStarterOwnRanges(t *testing.T) {
	own := siteStarterOwnRanges(t)
	ranges := own[generator.WebRuntimePackage]
	if len(ranges) != len(generator.SiteStarterKindNames()) {
		t.Fatalf("site starters declare %s as %v, want one range per starter kind %v (all ranges: %v)",
			generator.WebRuntimePackage, ranges, generator.SiteStarterKindNames(), own)
	}
	for _, rng := range ranges {
		if _, err := semver.NewConstraint(rng); err != nil {
			t.Errorf("site starter range %q for %s does not parse: %v", rng, generator.WebRuntimePackage, err)
		}
	}
}
