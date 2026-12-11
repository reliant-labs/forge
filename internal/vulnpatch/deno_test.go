package vulnpatch

import (
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/vulnscan"
)

func denoFinding(id, name, version string, fixed ...string) vulnscan.Finding {
	return vulnscan.Finding{
		ID: id, Severity: vulnscan.SeverityHigh, FixState: vulnscan.FixStateFixed, FixedIn: fixed,
		Package:   vulnscan.Package{Name: name, Version: version, Type: "npm", PURL: "pkg:npm/" + name + "@" + version},
		Locations: []string{"/edge/deno.lock"},
	}
}

// What deno 2.9 writes for an import map of lodash and chalk (chalk pulls in
// supports-color).
const denoLockV5 = `{
  "version": "5",
  "specifiers": {
    "npm:chalk@2.4.2": "2.4.2",
    "npm:lodash@^4.17.20": "4.17.20"
  },
  "npm": {
    "chalk@2.4.2": {"integrity": "sha512-x", "dependencies": ["supports-color"]},
    "lodash@4.17.20": {"integrity": "sha512-y"},
    "supports-color@5.5.0": {"integrity": "sha512-z"},
    "@std/path@1.0.0": {"integrity": "sha512-w"}
  },
  "workspace": {"dependencies": ["npm:chalk@2.4.2", "npm:lodash@^4.17.20"]}
}
`

const denoJSON = `{
  "imports": {
    "lodash": "npm:lodash@^4.17.20",
    "chalk": "npm:chalk@2.4.2",
    "path": "npm:@std/path@1.0.0/posix",
    "std/": "https://deno.land/std@0.140.0/"
  }
}
`

func TestDenoDirectImportIsAddedKeepingItsRange(t *testing.T) {
	t.Parallel()
	root := writeTree(t, map[string]string{"edge/deno.lock": denoLockV5, "edge/deno.json": denoJSON})
	doc, fr := patch(t, root, []vulnscan.Finding{
		denoFinding("GHSA-35jh-r3h4-6jhm", "lodash", "4.17.20", "4.17.21"),
		denoFinding("GHSA-29mw-wpgm-hmr9", "lodash", "4.17.20", "4.17.21"),
		denoFinding("GHSA-c", "chalk", "2.4.2", "2.4.3"),
	}, Options{}, nil, nil)
	wantCmds(t, fr, "edge: deno add npm:lodash@^4.17.21 npm:chalk@2.4.3")
	if doc.ExitCode != ExitOK || doc.Summary.Bumped != 3 {
		t.Fatalf("exit %d summary %+v: %+v", doc.ExitCode, doc.Summary, doc.Findings)
	}
	if r := doc.Findings[0]; r.Ecosystem != EcosystemDeno || r.Target != "4.17.21" || strings.Join(r.Manifests, ",") != "edge/deno.json,edge/deno.lock" {
		t.Errorf("result = %+v", r)
	}
}

// A package only another one pulls in has no override in Deno: skipped for
// the agent, naming the lock.
func TestDenoTransitiveIsSkipped(t *testing.T) {
	t.Parallel()
	root := writeTree(t, map[string]string{"edge/deno.lock": denoLockV5, "edge/deno.json": denoJSON})
	doc, fr := patch(t, root, []vulnscan.Finding{denoFinding("GHSA-s", "supports-color", "5.5.0", "5.5.1")}, Options{}, nil, nil)
	wantCmds(t, fr)
	if doc.Summary.Skipped != 1 || !strings.Contains(doc.Findings[0].Reason, "transitive in edge/deno.lock") {
		t.Fatalf("%+v", doc.Findings)
	}
}

// With no deno.json, the import is inline in the code.
func TestDenoInlineImportIsSkipped(t *testing.T) {
	t.Parallel()
	root := writeTree(t, map[string]string{"edge/deno.lock": denoLockV5})
	doc, _ := patch(t, root, []vulnscan.Finding{denoFinding("GHSA-1", "lodash", "4.17.20", "4.17.21")}, Options{}, nil, nil)
	if doc.Summary.Skipped != 1 || !strings.Contains(doc.Findings[0].Reason, "inline npm: import") {
		t.Fatalf("%+v", doc.Findings)
	}
}

func TestDenoJSRPackageIsNotNPM(t *testing.T) {
	t.Parallel()
	root := writeTree(t, map[string]string{"edge/deno.lock": denoLockV5, "edge/deno.json": denoJSON})
	f := denoFinding("GHSA-j", "@std/http", "0.224.0", "0.224.5")
	f.Package.PURL = "pkg:npm/%40std/http@0.224.0?repository_url=https%3A%2F%2Fjsr.io"
	doc, _ := patch(t, root, []vulnscan.Finding{f}, Options{}, nil, nil)
	if doc.Summary.Skipped != 1 || !strings.Contains(doc.Findings[0].Reason, "not an npm package") {
		t.Fatalf("%+v", doc.Findings)
	}
}

// A finding the scan found in a package-lock.json stays npm's, and
// --ecosystem deno leaves it out.
func TestDenoRoutingAndEcosystemFilter(t *testing.T) {
	t.Parallel()
	root := writeTree(t, map[string]string{"edge/deno.lock": denoLockV5, "edge/deno.json": denoJSON})
	npm := npmFinding("GHSA-n", "lodash", "4.17.20", "4.17.21")
	npm.Locations = []string{"/web/package-lock.json"}
	idx := &index{deno: []*denoLock{{}}}
	if isDenoFinding(npm, idx) {
		t.Error("a package-lock.json finding routed to Deno")
	}
	noLoc := npmFinding("GHSA-n", "lodash", "4.17.20", "4.17.21")
	if p, _ := NewPlan(root, []vulnscan.Finding{noLoc}, Options{}); p.Results[0].Ecosystem != EcosystemDeno {
		t.Errorf("a finding with no location in a Deno-only tree: %+v", p.Results[0])
	}
	doc, fr := patch(t, root, []vulnscan.Finding{denoFinding("GHSA-1", "lodash", "4.17.20", "4.17.21")}, Options{Ecosystems: []Ecosystem{EcosystemGo}}, nil, nil)
	wantCmds(t, fr)
	if len(doc.Findings) != 0 {
		t.Errorf("--ecosystem go kept a Deno finding: %+v", doc.Findings)
	}
}

func TestDenoMajorOnlyFixIsSkipped(t *testing.T) {
	t.Parallel()
	root := writeTree(t, map[string]string{"edge/deno.lock": denoLockV5, "edge/deno.json": denoJSON})
	doc, _ := patch(t, root, []vulnscan.Finding{denoFinding("GHSA-c", "chalk", "2.4.2", "5.0.0")}, Options{}, nil, nil)
	if doc.Summary.Skipped != 1 || !strings.Contains(doc.Findings[0].Reason, "major") {
		t.Fatalf("%+v", doc.Findings)
	}
}

func TestParseNPMSpecifier(t *testing.T) {
	t.Parallel()
	for spec, want := range map[string][2]string{
		"npm:lodash@^4.17.20":         {"lodash", "^4.17.20"},
		"npm:lodash":                  {"lodash", ""},
		"npm:@std/path@1.0.0/posix":   {"@std/path", "1.0.0"},
		"npm:@supabase/supabase-js@2": {"@supabase/supabase-js", "2"},
		"npm:preact/hooks":            {"preact", ""},
	} {
		name, rng, ok := parseNPMSpecifier(spec)
		if !ok || name != want[0] || rng != want[1] {
			t.Errorf("%s: %q %q %v", spec, name, rng, ok)
		}
	}
	if _, _, ok := parseNPMSpecifier("jsr:@std/http@1"); ok {
		t.Error("a jsr: specifier read as npm")
	}
	d := &denoLock{npm: map[string][]string{}}
	for _, k := range []string{"@std/path@1.0.0", "react-dom@18.2.0_react@18.2.0", "lodash@4.17.20", "@s/a@1.2.3_@s/b@2.0.0"} {
		d.addNPM(k)
	}
	if d.npm["@std/path"][0] != "1.0.0" || d.npm["react-dom"][0] != "18.2.0" || d.npm["lodash"][0] != "4.17.20" || d.npm["@s/a"][0] != "1.2.3" {
		t.Errorf("lock keys read as %v", d.npm)
	}
}
