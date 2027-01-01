package lint

import (
	"fmt"

	"golang.org/x/mod/semver"
)

// forge lints with the golangci-lint on PATH whenever it can analyze the
// module, whatever its release (golangci_toolchain.go). Another release judges
// other things: v2.14.0 counts every exported type against revive's
// max-public-structs and v2.16.0 only the structs, so the same tree failed on a
// machine and passed in CI, with nothing saying which golangci-lint had judged
// it. The choice stays; the run says it is not the pin.

// noteOffPinGolangci prints one line, once per run, after a golangci-lint lane
// whose binary is not forge's pin. Under --quiet only a failing lane gets it: a
// clean quiet run stays its verdict alone. A binary whose release nothing
// states gets no line.
func (rc *lintRunCtx) noteOffPinGolangci(failed bool) {
	if rc.quiet && !failed {
		return
	}
	m := rc.memo()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.offPinNoted || !m.resolved || m.res.err != nil {
		return
	}
	// Build info first (no subprocess); a wrapper script or a build that
	// records "(devel)" is asked, as GolangciLintOnPath asks it.
	build, _ := m.tc.readBuild(m.res.path)
	ver := build.version
	if !semver.IsValid(ver) && m.tc.reportedVersion != nil {
		ver, _ = m.tc.reportedVersion(m.res.path)
	}
	if !semver.IsValid(ver) || ver == m.tc.pin {
		return
	}
	m.offPinNoted = true
	m.tc.notify(fmt.Sprintf("⚠️  golangci-lint at %s is %s, not forge's pin %s, so this verdict can differ from a CI that runs the pin (`forge tools install golangci-lint` installs it)",
		m.res.path, ver, m.tc.pin))
}
