package lint

// Skipping a by-file lane whose files the scope does not hold.
//
// A scopeByFile lane runs over the whole project and the scope filters its
// findings afterwards. That is right for a lane whose findings can land
// anywhere, and wasted for one whose findings can only name one kind of
// file: `forge lint --scope frontends/web/src/components/Gtm` ran buf lint
// over every proto (3m on a loaded machine, then "context deadline
// exceeded", which failed the scoped run as a gating lane) and the
// scaffold-ownership walk over every Go file (1m55s), to report findings
// the scope would have dropped (forge bug report ee3e9c3f).
//
// A lane that can only report on certain files declares them
// (linterStep.reportsOn), and a scope holding none of them — under its paths
// or the companion half of a service it reaches (lint_scope_service.go) —
// skips the lane with a one-line note, as a Go-package lane skips a scope
// with no Go package. The unscoped run still runs every lane.

import (
	"io/fs"
	"path"
	"path/filepath"
	"strings"
)

// fileKind is the set of files a lane's findings can name.
type fileKind struct {
	// what names the kind in the skip note: "no <what> under --scope".
	what string
	// match reports whether a project-relative, slash-separated path is of
	// the kind.
	match func(rel string) bool
}

var (
	// kindProto is what buf lints and formats: proto sources, and the buf
	// configuration whose errors buf reports against it.
	kindProto = fileKind{what: "proto file", match: func(rel string) bool {
		switch path.Base(rel) {
		case "buf.yaml", "buf.work.yaml", "buf.lock":
			return true
		}
		return strings.HasSuffix(rel, ".proto")
	}}
	kindGo  = fileKind{what: "Go file", match: func(rel string) bool { return strings.HasSuffix(rel, ".go") }}
	kindSQL = fileKind{what: "SQL file", match: func(rel string) bool { return strings.HasSuffix(rel, ".sql") }}
	kindKCL = fileKind{what: "KCL file", match: func(rel string) bool { return strings.HasSuffix(rel, ".k") }}
)

// holds reports whether the scope — its paths and the companions it reports
// — holds a file of kind k. A nil scope is the whole project and holds
// everything. The walk stops at the first match, and skips the trees no lane
// lints (node_modules, .git), which in a frontend dwarf the source.
func (s *lintScope) holds(k fileKind) bool {
	if s == nil {
		return true
	}
	if held, ok := s.held[k.what]; ok {
		return held
	}
	held := false
	for _, p := range append(append([]string(nil), s.paths...), s.companions...) {
		if s.walkHolds(scopeRel(p), k) {
			held = true
			break
		}
	}
	if s.held == nil {
		s.held = map[string]bool{}
	}
	s.held[k.what] = held
	return held
}

// walkHolds reports whether the project-relative path rel is, or contains, a
// file of kind k.
func (s *lintScope) walkHolds(rel string, k fileKind) bool {
	found := false
	_ = filepath.WalkDir(filepath.Join(s.root, filepath.FromSlash(rel)), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // an unreadable subtree holds nothing the lanes could read either
		}
		if d.IsDir() {
			if name := d.Name(); name == "node_modules" || name == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		r, err := filepath.Rel(s.root, p)
		if err != nil {
			return nil //nolint:nilerr // not under the root: not the project's file
		}
		if k.match(filepath.ToSlash(r)) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}

// kindSkipMsg is the note a lane skipped by holds prints.
func kindSkipMsg(k fileKind, lane string) string {
	return "no " + k.what + " under --scope — skipping " + lane
}
