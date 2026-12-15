package testcapture

import (
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/reliant-labs/forge/pkg/testreport"
)

// Quarantine forgiveness: a quarantined test still runs and is recorded, and
// its failure does not fail the lane.
//
// Capture judges the `go test -json` stream it already reads. When the
// command failed and every failure in the stream is a test the quarantine
// list names, capture exits 0 instead of the command's status, and prints one
// QuarantinedMarker line per forgiven test. The record is unchanged: the
// lane's results.json keeps the failure and capture.json keeps the command's
// exit status, so flake scoring still sees it.
//
// The judgment is conservative. Anything capture cannot attribute to a
// quarantined test keeps the command's status: a build failure, a package
// that failed with no failing test (TestMain, a leak check), package-level
// output it does not recognise, a test that never finished with nothing to
// say why (os.Exit), a panic or timeout attributed to a test that is not
// quarantined, a stream that stopped before a package finished, an exit
// status other than `go test`'s 1, or a -failfast run.

// QuarantinedMarker starts the line capture prints for each forgiven test.
// `forge ci gate` counts these lines to say a row passed by forgiveness.
const QuarantinedMarker = "QUARANTINED FAIL "

// EnvQuarantine switches forgiveness off when set to "off".
const EnvQuarantine = "FORGE_TEST_QUARANTINE"

// QuarantineOff reports whether the environment switched forgiveness off.
func QuarantineOff(getenv func(string) string) bool {
	return strings.EqualFold(strings.TrimSpace(getenv(EnvQuarantine)), "off")
}

// QuarantinedTest is one quarantine entry as forgiveness reads it.
type QuarantinedTest struct {
	// Package is the Go import path; Test the top-level test.
	Package string
	Test    string
	Owner   string
	Issue   string
	// Path is the entry's file, relative to the project root.
	Path      string
	ExpiresAt time.Time // zero: never overdue
}

// Quarantine is the set of quarantined Go tests capture forgives.
type Quarantine struct {
	tests map[testKey]QuarantinedTest
}

// NewQuarantine indexes entries by package and top-level test. An entry
// without a package or test is ignored.
func NewQuarantine(entries []QuarantinedTest) *Quarantine {
	q := &Quarantine{tests: map[testKey]QuarantinedTest{}}
	for _, e := range entries {
		if e.Package == "" || e.Test == "" {
			continue
		}
		q.tests[testKey{pkg: e.Package, test: e.Test}] = e
	}
	return q
}

// Len is the number of quarantined tests.
func (q *Quarantine) Len() int {
	if q == nil {
		return 0
	}
	return len(q.tests)
}

// lookup finds the entry covering test (at any subtest depth) in pkg.
func (q *Quarantine) lookup(pkg, test string) (QuarantinedTest, bool) {
	if q == nil {
		return QuarantinedTest{}, false
	}
	top, _, _ := strings.Cut(test, "/")
	e, ok := q.tests[testKey{pkg: pkg, test: top}]
	return e, ok
}

// Forgiveness is capture's judgment of a failed command's stream.
type Forgiveness struct {
	// Forgiven: every failure was a quarantined test's, and capture exits 0.
	Forgiven bool
	// Tests are the quarantined top-level tests that failed, sorted. Set
	// whether or not the failure was forgiven.
	Tests []QuarantinedTest
	// Reason says why a failure that involved a quarantined test was not
	// forgiven; "" when it was, or when no quarantined test failed.
	Reason string
	// Aborted are the packages whose test binary a quarantined test's panic
	// or timeout ended: their tests after it never ran.
	Aborted []string
}

// judge folds a `go test -json` stream into the facts forgiveness needs. It
// holds only failures and the tests still running, never every test.
type judge struct {
	q      *Quarantine
	pkgs   map[string]*judgePkg
	events int
	// buildFailed is the first package whose build failed.
	buildFailed string
	// stray is the first non-event line that reads as a failure.
	stray string
}

type judgePkg struct {
	// done is the package's own terminal action ("" while it runs).
	done string
	// failed and running are tests (any depth) that failed, and that
	// started and have not finished.
	failed  map[string]bool
	running map[string]bool
	crashes []*judgeCrash
	// collecting is the timeout whose running-tests list is being read.
	collecting *judgeCrash
	// unexplained is the first package-level output line that is not one
	// cmd/go prints for a failed package of failed tests.
	unexplained string
}

// judgeCrash is a panic, fatal error or timeout, by the test its output was
// attributed to. A timeout also lists the tests it found running.
type judgeCrash struct {
	test    string
	timeout bool
	running []string
}

func newJudge(q *Quarantine) *judge {
	return &judge{q: q, pkgs: map[string]*judgePkg{}}
}

func (j *judge) pkg(path string) *judgePkg {
	p, ok := j.pkgs[path]
	if !ok {
		p = &judgePkg{failed: map[string]bool{}, running: map[string]bool{}}
		j.pkgs[path] = p
	}
	return p
}

// pkgFailLine is the package result line cmd/go prints for a package whose
// tests failed: FAIL, a tab, the import path, a tab and the elapsed time.
// "[build failed]" and "[setup failed]" are not it.
var pkgFailLine = regexp.MustCompile(`^FAIL\t\S+\t[0-9.]+s(\tcoverage: .*)?$`)

// runningTestLine is one test in a timeout panic's "running tests:" list.
var runningTestLine = regexp.MustCompile(`^\t\t(\S+) \(.*\)$`)

// event folds one event in.
func (j *judge) event(ev Event) {
	j.events++
	path := ev.Package
	if path == "" {
		path = ev.ImportPath
	}
	if i := strings.Index(path, " ["); i > 0 {
		path = path[:i]
	}
	if ev.Action == "build-fail" {
		if j.buildFailed == "" {
			j.buildFailed = path
			if j.buildFailed == "" {
				j.buildFailed = "(unnamed)"
			}
		}
		return
	}
	if path == "" {
		return
	}
	p := j.pkg(path)
	switch ev.Action {
	case "run":
		if ev.Test != "" {
			p.running[ev.Test] = true
		}
	case "pass", "skip", "fail":
		if ev.Test == "" {
			p.done = ev.Action
			return
		}
		delete(p.running, ev.Test)
		if ev.Action == "fail" {
			p.failed[ev.Test] = true
		}
	case "output":
		p.output(ev.Test, ev.Output)
	}
}

func (p *judgePkg) output(test, out string) {
	line := strings.TrimRight(out, "\r\n")
	if c := p.collecting; c != nil {
		if m := runningTestLine.FindStringSubmatch(line); m != nil {
			c.running = append(c.running, m[1])
			return
		}
		if strings.TrimSpace(line) == "running tests:" {
			return
		}
		p.collecting = nil
	}
	if strings.HasPrefix(line, "panic: ") || strings.HasPrefix(line, "fatal error: ") {
		c := &judgeCrash{test: test, timeout: strings.HasPrefix(line, "panic: test timed out")}
		p.crashes = append(p.crashes, c)
		if c.timeout {
			p.collecting = c
		}
		return
	}
	if test != "" || p.unexplained != "" {
		return
	}
	switch {
	case strings.TrimSpace(line) == "", line == "FAIL", pkgFailLine.MatchString(line), strings.HasPrefix(line, "coverage: "):
	default:
		p.unexplained = line
	}
}

// text folds in a line that was not an event: a wrapper's own output, or
// cmd/go's when it could not run `go test -json` at all.
func (j *judge) text(line string) {
	t := strings.TrimSpace(line)
	if j.stray != "" || t == "" {
		return
	}
	for _, p := range []string{"FAIL", "panic:", "fatal error:", "--- FAIL", "# "} {
		if strings.HasPrefix(t, p) {
			j.stray = t
			return
		}
	}
}

// verdict judges the stream of a command that exited with code.
func (j *judge) verdict(code int, argv []string) Forgiveness {
	var f Forgiveness
	if code == 0 {
		return f
	}
	seen := map[testKey]bool{}
	addTest := func(pkg, test string) bool {
		e, ok := j.q.lookup(pkg, test)
		if ok {
			k := testKey{pkg: e.Package, test: e.Test}
			if !seen[k] {
				seen[k] = true
				f.Tests = append(f.Tests, e)
			}
		}
		return ok
	}
	reason := j.refuse(code, argv)
	paths := make([]string, 0, len(j.pkgs))
	for path := range j.pkgs {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	failedPkgs := 0
	for _, path := range paths {
		p := j.pkgs[path]
		if p.done == "" {
			// Covered failures are still collected, so a refusal can name
			// the quarantined tests it did not forgive.
			for t := range p.failed {
				addTest(path, t)
			}
			if reason == "" {
				reason = fmt.Sprintf("the stream ended before package %s finished", path)
			}
			continue
		}
		if p.done != "fail" {
			continue
		}
		failedPkgs++
		why, aborted := p.judge(path, addTest)
		if why != "" && reason == "" {
			reason = why
		}
		if aborted {
			f.Aborted = append(f.Aborted, path)
		}
	}
	if reason == "" && failedPkgs == 0 {
		reason = fmt.Sprintf("the command exited with status %d and no package failed", code)
	}
	sort.Slice(f.Tests, func(a, b int) bool {
		if f.Tests[a].Package != f.Tests[b].Package {
			return f.Tests[a].Package < f.Tests[b].Package
		}
		return f.Tests[a].Test < f.Tests[b].Test
	})
	if reason != "" || len(f.Tests) == 0 {
		f.Reason = reason
		f.Aborted = nil
		return f
	}
	f.Forgiven = true
	return f
}

// refuse is why the whole stream cannot be forgiven whatever its packages
// say; "" when it can be judged package by package.
func (j *judge) refuse(code int, argv []string) string {
	switch {
	case j.q.Len() == 0:
		return "no test is quarantined"
	case j.events == 0:
		return "the command printed no go test -json events"
	case code != 1:
		return fmt.Sprintf("exit status %d is not go test's test-failure status 1", code)
	case failfast(argv):
		return "-failfast stops a package at its first failure, so the tests after a quarantined one did not run"
	case j.buildFailed != "":
		return fmt.Sprintf("package %s did not build", j.buildFailed)
	case j.stray != "":
		return fmt.Sprintf("the command printed %q outside the go test -json stream", truncate(j.stray, 120))
	}
	return ""
}

// judge decides one failed package: why it cannot be forgiven ("" when it
// can), and whether a quarantined test's crash cut it short. covered records
// and reports a quarantined test.
func (p *judgePkg) judge(path string, covered func(pkg, test string) bool) (why string, aborted bool) {
	failed := sortedKeys(p.failed)
	running := sortedKeys(p.running)
	for _, t := range failed {
		if !covered(path, t) && why == "" {
			why = fmt.Sprintf("%s %s failed and is not quarantined", path, t)
		}
	}
	if why != "" {
		return why, false
	}
	if len(failed) == 0 && len(running) == 0 && len(p.crashes) == 0 {
		return fmt.Sprintf("package %s failed with no failing test (TestMain, or a check after the tests)", path), false
	}
	if p.unexplained != "" {
		return fmt.Sprintf("package %s printed %q, which no failed test explains", path, truncate(p.unexplained, 120)), false
	}
	for _, t := range running {
		if !covered(path, t) {
			return fmt.Sprintf("%s %s never finished and is not quarantined", path, t), false
		}
	}
	for _, c := range p.crashes {
		what := "a panic"
		if c.timeout {
			what = "a timeout"
		}
		if c.test == "" {
			return fmt.Sprintf("package %s had %s outside any test", path, what), false
		}
		if !covered(path, c.test) {
			return fmt.Sprintf("package %s had %s in %s, which is not quarantined", path, what, c.test), false
		}
		if c.timeout {
			if len(c.running) == 0 {
				return fmt.Sprintf("package %s timed out and its running tests could not be read", path), false
			}
			for _, t := range c.running {
				if !covered(path, t) {
					return fmt.Sprintf("package %s timed out while %s, which is not quarantined, was running", path, t), false
				}
			}
		}
	}
	if len(running) > 0 && len(p.crashes) == 0 {
		return fmt.Sprintf("%s %s never finished and nothing says why (os.Exit?)", path, running[0]), false
	}
	return "", len(p.crashes) > 0
}

// failfast reports a command that passes -failfast to go test.
func failfast(argv []string) bool {
	for _, a := range argv {
		if a == "-args" {
			break
		}
		switch a {
		case "-failfast", "--failfast", "-failfast=true", "-test.failfast", "-test.failfast=true":
			return true
		}
	}
	return false
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// Overdue reports whether the entry's expires_at has passed at now.
func (e QuarantinedTest) Overdue(now time.Time) bool {
	return !e.ExpiresAt.IsZero() && !now.Before(e.ExpiresAt)
}

// Line is the QuarantinedMarker line for the entry:
// `QUARANTINED FAIL <pkg> <Test> (owner X, expires Y[, OVERDUE])`.
func (e QuarantinedTest) Line(now time.Time) string {
	owner := e.Owner
	if owner == "" {
		owner = "none"
	}
	expires := "never"
	if !e.ExpiresAt.IsZero() {
		expires = e.ExpiresAt.UTC().Format(time.RFC3339)
	}
	s := fmt.Sprintf("%s%s %s (owner %s, expires %s", QuarantinedMarker, e.Package, e.Test, owner, expires)
	if e.Overdue(now) {
		s += ", OVERDUE"
	}
	return s + ")"
}

// report prints the judgment: one marker line per forgiven test, or why a
// failure that involved a quarantined test still fails the lane.
func (f Forgiveness) report(w io.Writer, now time.Time) {
	if len(f.Tests) == 0 {
		return
	}
	if !f.Forgiven {
		fmt.Fprintf(w, "forge test capture: %d quarantined test(s) failed, but the lane still fails: %s\n", len(f.Tests), f.Reason)
		return
	}
	for _, e := range f.Tests {
		fmt.Fprintln(w, e.Line(now))
	}
	for _, p := range f.Aborted {
		fmt.Fprintf(w, "forge test capture: warning: a quarantined test's panic or timeout ended package %s: its tests after it did not run\n", p)
	}
	fmt.Fprintf(w, "forge test capture: every failure was a quarantined test's (%d), so the lane passes; the record keeps the failures. Delete or fix each test and remove its ci/quarantine/ entry.\n", len(f.Tests))
}

// laneQuarantined is the record's view of the forgiven tests.
func (f Forgiveness) laneQuarantined(now time.Time) []testreport.LaneQuarantined {
	if !f.Forgiven {
		return nil
	}
	out := make([]testreport.LaneQuarantined, 0, len(f.Tests))
	for _, e := range f.Tests {
		q := testreport.LaneQuarantined{
			Test:    testreport.TestID{Lang: testreport.LangGo, Package: e.Package, Name: e.Test},
			Owner:   e.Owner,
			Issue:   e.Issue,
			Path:    e.Path,
			Overdue: e.Overdue(now),
		}
		if !e.ExpiresAt.IsZero() {
			t := e.ExpiresAt.UTC()
			q.ExpiresAt = &t
		}
		out = append(out, q)
	}
	return out
}
