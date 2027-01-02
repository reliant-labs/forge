package codemod

import (
	"go/version"
	"regexp"

	"github.com/reliant-labs/forge/internal/releasekey"
	"github.com/reliant-labs/forge/internal/templates"
)

// templatefix_go_toolchain.go — a project builds with a standard library that
// has no known vulnerabilities.
//
// A scaffolded go.mod named only its `go` line, forge's minimum, and that
// release's standard library has vulnerabilities the project's code calls, so
// `forge ci vuln-scan` failed a fresh project. The scaffold now adds a
// `toolchain` line; go.mod is the project's, so this adds it to an existing
// one, or raises an older one, and never lowers one. go.work gets it too: in
// workspace mode Go reads the workspace's lines, not the module's.

// goToolchainFixMinimum is the Go minor the toolchain line patches. An older
// `go` line belongs to an older forge, whose upgrade moves the line itself.
const goToolchainFixMinimum = "go1.27"

var (
	// golangStageRE is a Dockerfile stage built from the official image, and
	// toolchainAutoRE what lets the go.mod toolchain line take effect in it:
	// the image itself sets GOTOOLCHAIN=local. A comment that names it sets
	// nothing.
	golangStageRE   = regexp.MustCompile(`(?mi)^FROM[ \t]+(--\S+[ \t]+)*(docker\.io/(library/)?)?golang:`)
	toolchainAutoRE = regexp.MustCompile(`(?m)^[^#\n]*GOTOOLCHAIN[ =]+\S*auto`)

	goDirectiveRE        = regexp.MustCompile(`(?m)^go[ \t]+([0-9][0-9a-z.]*)[ \t]*(//.*)?$`)
	toolchainDirectiveRE = regexp.MustCompile(`(?m)^toolchain[ \t]+(\S+)`)
)

func init() {
	registerTemplateFix(templateFix{
		name:    "go-toolchain-patched",
		version: releasekey.Next,
		short:   "Build with a Go toolchain whose standard library is patched",
		long: `Add "toolchain ` + templates.GoToolchain + `" to go.mod, gen/go.mod and go.work, or
raise an older toolchain line to it.

The "go" line is the minimum forge needs, and that release's standard library
has vulnerabilities which "forge ci vuln-scan" reports. A "toolchain" line
builds and scans with the patched release without raising the minimum: Go
honours it only in the main module or workspace, and GOTOOLCHAIN=local ignores
it.

A toolchain line is never lowered, and one that names something other than a Go
release is left alone. A Dockerfile that builds from a golang image without
GOTOOLCHAIN=auto is listed, not rewritten.`,
		candidates: func(string) ([]string, error) { return []string{"Dockerfile", "gen/go.mod", "go.mod", "go.work"}, nil },
		ready:      templateContains(templates.ProjectTemplates(), "go.mod.tmpl", "goToolchain"),
		rewrite:    rewriteGoToolchain,
	})
}

func rewriteGoToolchain(rel string, src []byte) (out []byte, note, next string) {
	if rel == "Dockerfile" {
		// The scaffolded builder sets it; one that lost it compiles with
		// whatever its image carries, not with go.mod's toolchain line.
		if golangStageRE.Match(src) && !toolchainAutoRE.Match(src) {
			return nil, "", "builds from a golang image, which sets GOTOOLCHAIN=local, so go.mod's toolchain line does not apply to the binary it ships: add `ENV GOTOOLCHAIN=auto` to the builder stage, or pin an image of at least " + templates.GoToolchain
		}
		return nil, "", ""
	}
	m := goDirectiveRE.FindSubmatchIndex(src)
	if len(m) == 0 {
		return nil, "", ""
	}
	goLine := "go" + string(src[m[2]:m[3]])
	if version.Compare(goLine, goToolchainFixMinimum) < 0 || version.Compare(goLine, templates.GoToolchain) >= 0 {
		return nil, "", ""
	}
	raised := "build with " + templates.GoToolchain + ", whose standard library is patched"
	if have := toolchainDirectiveRE.FindSubmatchIndex(src); len(have) > 0 {
		pinned := string(src[have[2]:have[3]])
		if !version.IsValid(pinned) || version.Compare(pinned, templates.GoToolchain) >= 0 {
			return nil, "", ""
		}
		out = append(out, src[:have[2]]...)
		out = append(out, templates.GoToolchain...)
		return append(out, src[have[3]:]...), raised, ""
	}
	// After the go line, ahead of its newline.
	end := m[1]
	out = append(out, src[:end]...)
	out = append(out, "\n\ntoolchain "+templates.GoToolchain...)
	out = append(out, src[end:]...)
	return out, raised, ""
}
