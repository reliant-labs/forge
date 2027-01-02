package codemod

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/reliant-labs/forge/internal/frontenddeps"
	"github.com/reliant-labs/forge/internal/releasekey"
	"github.com/reliant-labs/forge/internal/templates"
)

// templatefix_workspace_ci.go — CI caches the lockfile a workspace has.
//
// A pnpm workspace has one lockfile, at its root. The scaffolded workflows
// keyed actions/setup-node's cache on each frontend's own pnpm-lock.yaml,
// which no member has, and setup-node fails the job when a
// cache-dependency-path resolves to nothing. The workflows are the project's
// from birth, so this repoints the paths of an existing one.
//
// Their install steps are left alone: `pnpm install` run in a member installs
// the whole workspace.

const workspaceCIRootLock = "pnpm-lock.yaml"

var (
	// workspaceCIInlinePath is the one-line form e2e.yml and deploy.yml write.
	workspaceCIInlinePath = regexp.MustCompile(`^(\s*cache-dependency-path:\s*)(["']?)([\w./-]+)/pnpm-lock\.yaml(["']?)$`)
	// workspaceCIBlockStart opens the multi-line form ci.yml writes, and
	// workspaceCIBlockPath is one of its lines.
	workspaceCIBlockStart = regexp.MustCompile(`^(\s*)cache-dependency-path:\s*\|\s*$`)
	workspaceCIBlockPath  = regexp.MustCompile(`^(\s*)([\w./-]+)/pnpm-lock\.yaml$`)
	// workspaceCILockRef is any other mention of a frontend's own lockfile.
	workspaceCILockRef = regexp.MustCompile(`([\w.-]+(?:/[\w.-]+)*)/pnpm-lock\.yaml`)
)

func init() {
	registerTemplateFix(templateFix{
		name:    "workspace-ci-lockfile",
		version: releasekey.Next,
		short:   "Point a workspace project's CI caches at the root pnpm-lock.yaml",
		long: `Repoint cache-dependency-path in a workspace project's GitHub workflows from
frontends/<name>/pnpm-lock.yaml to the root pnpm-lock.yaml.

A pnpm workspace has one lockfile, at its root, and actions/setup-node fails the
job when a cache-dependency-path resolves to nothing.

Only a cache-dependency-path naming a workspace member that has no lockfile of
its own is changed. Any other mention of one is listed, with the edit to make.`,
		candidates: workspaceCICandidates,
		ready:      templateContains(templates.CITemplates("github"), "ci.yml.tmpl", ".LockPath"),
		rewriteIn:  rewriteWorkspaceCILockPaths,
	})
}

// workspaceCICandidates is the scaffolded workflows that set up Node, in a
// project whose root is a pnpm workspace.
func workspaceCICandidates(dir string) ([]string, error) {
	if _, err := os.Stat(filepath.Join(dir, "pnpm-workspace.yaml")); err != nil {
		return nil, nil
	}
	return []string{
		".github/workflows/ci.yml",
		".github/workflows/deploy.yml",
		".github/workflows/e2e.yml",
	}, nil
}

// memberWithoutLockfile reports whether rel is a member of the root workspace
// with no lockfile of its own, so that naming one in CI names nothing.
func memberWithoutLockfile(dir, rel string) bool {
	member := filepath.Join(dir, filepath.FromSlash(rel))
	if _, err := os.Stat(filepath.Join(member, "package.json")); err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(member, workspaceCIRootLock)); err == nil {
		return false
	}
	return frontenddeps.PnpmMemberRoot(dir, rel) == "."
}

func rewriteWorkspaceCILockPaths(dir, _ string, src []byte) (out []byte, note, next string) {
	lines := strings.Split(string(src), "\n")
	kept := make([]string, 0, len(lines))
	var leftover []string
	changed := false
	// blockIndent is the indentation of the open `cache-dependency-path: |`
	// key (-1 outside one); rooted says the block already lists the root lock.
	blockIndent, rooted := -1, false
	for i, line := range lines {
		bare := strings.TrimSuffix(line, "\r")
		eol := line[len(bare):]
		if blockIndent >= 0 {
			if indent := len(bare) - len(strings.TrimLeft(bare, " ")); indent <= blockIndent && strings.TrimSpace(bare) != "" {
				blockIndent = -1
			}
		}
		switch {
		case workspaceCIBlockStart.MatchString(bare):
			blockIndent = len(workspaceCIBlockStart.FindStringSubmatch(bare)[1])
			rooted = blockListsRootLock(lines[i+1:], blockIndent)
		case blockIndent >= 0:
			if m := workspaceCIBlockPath.FindStringSubmatch(bare); len(m) > 0 && memberWithoutLockfile(dir, m[2]) {
				changed = true
				if !rooted {
					kept = append(kept, m[1]+workspaceCIRootLock+eol)
					rooted = true
				}
				continue
			}
		default:
			if m := workspaceCIInlinePath.FindStringSubmatch(bare); len(m) > 0 && m[2] == m[4] && memberWithoutLockfile(dir, m[3]) {
				changed = true
				kept = append(kept, m[1]+m[2]+workspaceCIRootLock+m[4]+eol)
				continue
			}
		}
		if !strings.HasPrefix(strings.TrimSpace(bare), "#") {
			for _, m := range workspaceCILockRef.FindAllStringSubmatch(bare, -1) {
				if memberWithoutLockfile(dir, m[1]) && !slices.Contains(leftover, m[0]) {
					leftover = append(leftover, m[0])
				}
			}
		}
		kept = append(kept, line)
	}
	if len(leftover) > 0 {
		next = "names " + strings.Join(leftover, ", ") + ", which does not exist: the workspace's one lockfile is " + workspaceCIRootLock + " at the project root"
	}
	if changed {
		out = []byte(strings.Join(kept, "\n"))
		note = "cache on the workspace's " + workspaceCIRootLock + ", not a member's"
	}
	return out, note, next
}

// blockListsRootLock reports whether the block scalar starting at lines,
// under a key indented by indent, already lists the root lockfile.
func blockListsRootLock(lines []string, indent int) bool {
	for _, line := range lines {
		text := strings.TrimSpace(line)
		if text == "" {
			continue
		}
		if len(line)-len(strings.TrimLeft(line, " ")) <= indent {
			return false
		}
		if text == workspaceCIRootLock {
			return true
		}
	}
	return false
}
