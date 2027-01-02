//go:build unix

package storage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dataInside are the kinds of file that stay a person's data wherever they
// are. reliant's internal/worktreereclaim has the same table.
var dataInside = map[string]string{
	"query-records": ".forge/audit/prod.jsonl",
	"env":           ".env",
	"data":          "data/x",
	"db":            "x.db",
	"secrets":       "secrets/key",
}

// git reports a wholly ignored tmp/ as one entry, and the reaper looks inside
// it: a person's data there holds the worktree, and both the preview and
// --apply name the file.
func TestWorktreeDataInsideAnIgnoredDirectoryHolds(t *testing.T) {
	if testing.Short() {
		t.Skip("builds real git repositories and worktrees; runs in task test")
	}
	cases := map[string]string{
		// One of each other kind of directory the reaper looks inside.
		"build-output": "dist/.env",
		"test-output":  "test-results/run/x.db",
		"tools":        ".tools/secrets/key",
		"forge-state":  ".forge/state/data/x",
	}
	for name, rel := range dataInside {
		cases["tmp-"+name] = "tmp/repo/" + rel
	}
	for name, rel := range cases {
		t.Run(name, func(t *testing.T) {
			repo, worktree := gitRepoWithWorktree(t)
			excludeInRepo(t, repo, "tmp/\ndist/\ntest-results/\n.tools/\n.forge/\n")
			path := filepath.Join(worktree, filepath.FromSlash(rel))
			writeIn(t, worktree, rel)
			ageDir(t, worktree)
			fakeLsof(t, unrelatedOpenFile, "exit 0")
			for _, apply := range []bool{false, true} {
				var out strings.Builder
				wantHeldData(t, reapOnce(t, Runner{Out: &out}, repo, apply), worktree)
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("apply=%v: %s was deleted: %v", apply, rel, err)
				}
				if !strings.Contains(out.String(), HoldData+" ("+rel) {
					t.Fatalf("apply=%v: output does not name %s:\n%s", apply, rel, out.String())
				}
			}
		})
	}
}

// What is not data inside an ignored directory still lets the worktree go:
// notes, a file the main checkout has too, and a symlink, whose target is
// neither read nor touched.
func TestWorktreeIgnoredDirectoryWithoutDataIsRemoved(t *testing.T) {
	if testing.Short() {
		t.Skip("builds real git repositories and worktrees; runs in task test")
	}
	for _, name := range []string{"notes", "copy", "symlink"} {
		t.Run(name, func(t *testing.T) {
			repo, worktree := gitRepoWithWorktree(t)
			excludeInRepo(t, repo, "tmp/\n")
			outside := filepath.Join(t.TempDir(), ".env")
			writeFile(t, outside, "KEY=1\n")
			writeFile(t, filepath.Join(repo, "tmp", ".env"), "KEY=1\n")
			writeFile(t, filepath.Join(worktree, "tmp", "notes.md"), "x")
			link := filepath.Join(worktree, "tmp", "linked")
			switch name {
			case "copy":
				writeFile(t, filepath.Join(worktree, "tmp", ".env"), "KEY=1\n")
			case "symlink":
				if err := os.Symlink(filepath.Dir(outside), link); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			}
			ageDir(t, worktree)
			if name == "symlink" {
				ageLink(t, link)
			}
			fakeLsof(t, unrelatedOpenFile, "exit 0")
			wantRemoved(t, reapOnce(t, Runner{}, repo, true), worktree)
			for _, p := range []string{outside, filepath.Join(repo, "tmp", ".env")} {
				if _, err := os.Stat(p); err != nil {
					t.Fatalf("a file outside the worktree was deleted: %v", err)
				}
			}
		})
	}
}

// Every directory on the rebuildable list is looked inside, unless it is named
// as one only a tool fills.
func TestDataJudgeLooksInsideRebuildableDirectories(t *testing.T) {
	for _, pattern := range DefaultWorktreeRebuildable() {
		rel := strings.ReplaceAll(strings.Trim(pattern, "/"), "*", "x")
		for name, file := range dataInside {
			dir := t.TempDir()
			writeIn(t, dir, rel+"/in/"+file)
			_, data, unchecked := (Runner{}).classifyStatus(dir, "", "!! "+rel+"/\x00")
			if want := !toolOnlyPath(rel); unchecked != "" || want != (len(data) == 1 && data[0] == rel+"/in/"+file) || (!want && len(data) != 0) {
				t.Errorf("%s in %s: got %v, %q, want held = %v", name, rel, data, unchecked, want)
			}
		}
	}
}

// An empty directory holds nothing to lose: .forge/tools and
// .forge/client-symbols/<env>/<app> are left behind empty. A never-listed one
// still holds, and so does a file beside an empty directory. reliant's
// internal/worktreereclaim has the same cases.
func TestDataJudgeEmptyDirectoryIsNotData(t *testing.T) {
	for _, c := range []struct {
		name, ignored, dir, file, held string
	}{
		{"empty", ".forge/", ".forge/tools", "", ""},
		{"empty below others", ".forge/", ".forge/client-symbols/dev/shop", "", ""},
		{"a file beside it", ".forge/", ".forge/client-symbols/dev/shop", ".forge/client-symbols/dev/app.map", ".forge/client-symbols/dev/app.map"},
		{"never-listed", "secrets/", "secrets", "", "secrets/"},
		{"never-listed below others", ".forge/", ".forge/hostinfra/idp", "", ".forge/hostinfra/idp/"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(c.dir)), 0o755); err != nil {
				t.Fatal(err)
			}
			if c.file != "" {
				writeIn(t, dir, c.file)
			}
			_, data, unchecked := (Runner{}).classifyStatus(dir, "", "!! "+c.ignored+"\x00")
			if got := strings.Join(data, ","); unchecked != "" || got != c.held {
				t.Errorf("got %q, %q, want %q", got, unchecked, c.held)
			}
		})
	}
}

func TestDataJudgeToolOnlyDirectoryInsideAnotherIsNotRead(t *testing.T) {
	dir := t.TempDir()
	writeIn(t, dir, "tmp/app/node_modules/pkg/data/x.json")
	writeIn(t, dir, "tmp/venv/lib/pkg/.env")
	if _, data, unchecked := (Runner{}).classifyStatus(dir, "", "!! tmp/\x00"); len(data) != 0 || unchecked != "" {
		t.Fatalf("got %v, %q, want nothing", data, unchecked)
	}
}

// A directory that cannot be read, or holds more than the walk may read, keeps
// the worktree and says so.
func TestWorktreeHoldsWhatItCannotCheck(t *testing.T) {
	if testing.Short() {
		t.Skip("builds real git repositories and worktrees; runs in task test")
	}
	repo, worktree := gitRepoWithWorktree(t)
	excludeInRepo(t, repo, "tmp/\n")
	for _, name := range []string{"a", "b", "c"} {
		writeIn(t, worktree, "tmp/deep/"+name)
	}
	// Without it git does not list tmp/ once deep cannot be read.
	writeIn(t, worktree, "tmp/notes.md")
	ageDir(t, worktree)
	fakeLsof(t, unrelatedOpenFile, "exit 0")
	wantUnchecked := func(detail string) {
		t.Helper()
		report := reapOnce(t, Runner{}, repo, true)
		if got := heldReason(report, worktree); got != HoldUnchecked || !strings.Contains(report.Held[0].Detail, detail) {
			t.Fatalf("held %+v, want %q saying %q", report.Held, HoldUnchecked, detail)
		}
	}
	limit := maxDataEntries
	t.Cleanup(func() { maxDataEntries = limit })
	maxDataEntries = 4 // deep, notes.md, a, b, c are five
	wantUnchecked("more than 4")
	maxDataEntries = 5
	if report := reapOnce(t, Runner{}, repo, false); len(report.Removable) != 1 {
		t.Fatalf("at the limit: held %+v, want removable", report.Held)
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads every directory")
	}
	deep := filepath.Join(worktree, "tmp", "deep")
	if err := os.Chmod(deep, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(deep, 0o700) })
	wantUnchecked("tmp/deep/ cannot be read")
}
