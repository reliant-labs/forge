package templates

import "go/version"

// GoToolchain is the Go release a generated project builds and is scanned
// with. It carries the standard library's security fixes: a project's `go`
// line is the minimum forge needs (defaultGoVersion), and that release's
// standard library has called vulnerabilities which fail the project's own
// vuln-go gate.
//
// It is written as a `toolchain` line and never as the `go` line: Go honours
// the line only in the main module or workspace, so nothing that depends on
// forge is asked for a newer Go, and a machine with GOTOOLCHAIN=local still
// builds with any Go the `go` line allows. Bump it with the toolchain line of
// forge's own go.mod (TestGoToolchainMatchesForgeGoMod).
const GoToolchain = "go1.27.5"

// goToolchainFor is the toolchain a module or workspace whose `go` line says
// goVersion names: GoToolchain, or "" when that line already requires it.
func goToolchainFor(goVersion string) string {
	if version.Compare("go"+goVersion, GoToolchain) >= 0 {
		return ""
	}
	return GoToolchain
}
