package frontenddeps

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const runtimePkg = "@reliantlabs/forge-web-runtime"

func manifest(spec string) string {
	return `{"name":"web","dependencies":{"` + runtimePkg + `":"` + spec + `","react":"19.0.0"}}`
}

func npmLock(member, spec string) string {
	return `{"lockfileVersion":3,"packages":{"` + member + `":{"name":"web","dependencies":{"` + runtimePkg + `":"` + spec + `","react":"19.0.0"}}}}`
}

func TestFindLockPrefersNearestAndStopsAtBoundary(t *testing.T) {
	root := t.TempDir()
	fe := filepath.Join(root, "frontends", "web")
	writeFileAt(t, root, "frontends/web/package.json", manifest("^0.9.0"))
	if _, ok := FindLock(fe, root); ok {
		t.Fatal("no lockfile anywhere, FindLock reported one")
	}

	writeFileAt(t, root, "package-lock.json", "{}")
	got, ok := FindLock(fe, root)
	if !ok || got.Dir != root || got.Runner != "npm" {
		t.Fatalf("workspace-root lockfile not found: %+v ok=%v", got, ok)
	}

	writeFileAt(t, root, "frontends/web/pnpm-lock.yaml", "")
	got, _ = FindLock(fe, root)
	if got.Dir != fe || got.Runner != "pnpm" {
		t.Fatalf("the frontend's own lockfile must win over the root's: %+v", got)
	}

	// A lockfile above the boundary is not this project's.
	outer := t.TempDir()
	writeFileAt(t, outer, "package-lock.json", "{}")
	inner := filepath.Join(outer, "proj")
	writeFileAt(t, inner, "frontends/web/package.json", manifest("^0.9.0"))
	if _, ok := FindLock(filepath.Join(inner, "frontends", "web"), inner); ok {
		t.Fatal("FindLock walked above stopAt")
	}
}

func TestLockDriftNPM(t *testing.T) {
	root := t.TempDir()
	fe := filepath.Join(root, "frontends", "web")
	writeFileAt(t, root, "frontends/web/package.json", manifest("^0.9.0"))
	lock := Lock{Dir: fe, File: "package-lock.json", Runner: "npm"}

	writeFileAt(t, fe, "package-lock.json", npmLock("", "^0.9.0"))
	if d, err := LockDrift(lock, fe); err != nil || d != nil {
		t.Fatalf("agreeing lock reported drift: %+v %v", d, err)
	}

	writeFileAt(t, fe, "package-lock.json", npmLock("", "0.8.0"))
	d, err := LockDrift(lock, fe)
	if err != nil || d == nil {
		t.Fatalf("stale lock not detected: %+v %v", d, err)
	}
	if len(d.Details) != 1 || !strings.Contains(d.Details[0], runtimePkg) ||
		!strings.Contains(d.Details[0], `"^0.9.0"`) || !strings.Contains(d.Details[0], `"0.8.0"`) {
		t.Fatalf("drift detail must name the package and both ranges: %v", d.Details)
	}

	// Narrowing to other packages ignores the runtime's drift.
	if d, _ := LockDrift(lock, fe, "react"); d != nil {
		t.Fatalf("drift outside the named packages was reported: %+v", d)
	}
	if d, _ := LockDrift(lock, fe, runtimePkg); d == nil {
		t.Fatal("drift in the named package was missed")
	}
}

func TestLockDriftNPMWorkspaceMember(t *testing.T) {
	root := t.TempDir()
	fe := filepath.Join(root, "frontends", "web")
	writeFileAt(t, root, "frontends/web/package.json", manifest("^0.9.0"))
	writeFileAt(t, root, "package-lock.json", npmLock("frontends/web", "0.8.0"))
	lock, ok := FindLock(fe, root)
	if !ok {
		t.Fatal("no lock")
	}
	if d, err := LockDrift(lock, fe); err != nil || d == nil {
		t.Fatalf("member drift under a root lockfile not detected: %+v %v", d, err)
	}
	writeFileAt(t, root, "package-lock.json", npmLock("frontends/web", "^0.9.0"))
	if d, err := LockDrift(lock, fe); err != nil || d != nil {
		t.Fatalf("agreeing member lock reported drift: %+v %v", d, err)
	}
}

func TestLockDriftNothingToCompare(t *testing.T) {
	root := t.TempDir()
	writeFileAt(t, root, "package.json", manifest("^0.9.0"))
	lock := Lock{Dir: root, File: "package-lock.json", Runner: "npm"}

	// Package not filed in the lockfile (a different member): not comparable.
	writeFileAt(t, root, "package-lock.json", npmLock("elsewhere", "0.8.0"))
	if d, err := LockDrift(lock, root); err != nil || d != nil {
		t.Fatalf("unfiled package must not be reported: %+v %v", d, err)
	}
	// Yarn's lockfile is not a per-package record.
	if d, err := LockDrift(Lock{Dir: root, File: "yarn.lock", Runner: "yarn"}, root); err != nil || d != nil {
		t.Fatalf("yarn must be skipped: %+v %v", d, err)
	}
	// No manifest.
	if d, err := LockDrift(lock, filepath.Join(root, "nope")); err != nil || d != nil {
		t.Fatalf("missing manifest must be skipped: %+v %v", d, err)
	}
}

func TestLockDriftPNPM(t *testing.T) {
	root := t.TempDir()
	fe := filepath.Join(root, "frontends", "web")
	writeFileAt(t, root, "frontends/web/package.json", manifest("^0.9.0"))
	lock := Lock{Dir: root, File: "pnpm-lock.yaml", Runner: "pnpm"}
	pnpm := func(spec string) string {
		return "lockfileVersion: '9.0'\nimporters:\n  frontends/web:\n    dependencies:\n      '" + runtimePkg +
			"':\n        specifier: " + spec + "\n        version: 0.9.1\n      react:\n        specifier: 19.0.0\n        version: 19.0.0\n"
	}
	writeFileAt(t, root, "pnpm-lock.yaml", pnpm("0.8.0"))
	if d, err := LockDrift(lock, fe); err != nil || d == nil {
		t.Fatalf("stale pnpm lock not detected: %+v %v", d, err)
	}
	writeFileAt(t, root, "pnpm-lock.yaml", pnpm("^0.9.0"))
	if d, err := LockDrift(lock, fe); err != nil || d != nil {
		t.Fatalf("agreeing pnpm lock reported drift: %+v %v", d, err)
	}
}

// pnpm records a package's own peers in its importer entry when it installs
// them (autoInstallPeers); the cases below are what `pnpm install
// --frozen-lockfile` accepts and refuses.
func TestLockDriftPeerDependencies(t *testing.T) {
	t.Parallel()
	const (
		noPeer = `{"name":"p"}`
		peer   = `{"peerDependencies":{"react":"*"}}`
	)
	optional := `{"peerDependencies":{"react":"*"},"peerDependenciesMeta":{"react":{"optional":true}}}`
	both := `{"peerDependencies":{"react":">=18"},"devDependencies":{"react":"^19.0.0"}}`
	lockfile := func(autoInstallPeers, section, spec string) string {
		out := "lockfileVersion: '9.0'\n"
		if autoInstallPeers != "" {
			out += "settings:\n  autoInstallPeers: " + autoInstallPeers + "\n"
		}
		if section == "" {
			return out + "importers:\n  pkg: {}\n"
		}
		return out + "importers:\n  pkg:\n    " + section + ":\n      react:\n        specifier: '" + spec + "'\n        version: 19.3.0\n"
	}
	cases := []struct {
		name, manifest, lock, want string
	}{
		{"an installed peer agrees", peer, lockfile("true", "dependencies", "*"), ""},
		{"an installed optional peer agrees", optional, lockfile("true", "dependencies", "*"), ""},
		{"a peer whose range moved is drift", peer, lockfile("true", "dependencies", "^18.0.0"), `package.json declares "*"`},
		{"a peer the lockfile lacks is drift", peer, lockfile("true", "", ""), "does not list it"},
		{"an optional peer the lockfile lacks is drift", optional, lockfile("true", "", ""), "does not list it"},
		{"peers are not recorded without autoInstallPeers", peer, lockfile("false", "", ""), ""},
		{"a lockfile that records no setting is not blamed", peer, lockfile("", "", ""), ""},
		{"a removed peer is drift", noPeer, lockfile("true", "dependencies", "*"), "no longer declares it"},
		{"a devDependency's range wins over the peer's", both, lockfile("true", "devDependencies", "^19.0.0"), ""},
		{"a stale devDependency is still drift", both, lockfile("true", "devDependencies", "^18.0.0"), `package.json declares "^19.0.0"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFileAt(t, root, "pkg/package.json", tc.manifest)
			writeFileAt(t, root, "pnpm-lock.yaml", tc.lock)
			lock := Lock{Dir: root, File: "pnpm-lock.yaml", Runner: "pnpm"}
			for _, only := range [][]string{nil, {"react"}} {
				d, err := LockDrift(lock, filepath.Join(root, "pkg"), only...)
				if err != nil {
					t.Fatal(err)
				}
				switch {
				case tc.want == "" && d != nil:
					t.Errorf("only=%v: unexpected drift: %q", only, d.Details)
				case tc.want != "" && (d == nil || len(d.Details) != 1 || !strings.Contains(d.Details[0], tc.want)):
					t.Errorf("only=%v: want drift containing %q, got %+v", only, tc.want, d)
				}
			}
			if d, err := LockDrift(Lock{Dir: root, File: "pnpm-lock.yaml", Runner: "pnpm"}, filepath.Join(root, "pkg"), "typescript"); err != nil || d != nil {
				t.Errorf("only=typescript must not report react: %+v %v", d, err)
			}
		})
	}

	// npm records peers under its own peerDependencies key, which is not
	// compared: a manifest that declares one is not drift.
	t.Run("npm", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		writeFileAt(t, root, "package.json", `{"dependencies":{"ms":"^2.0.0"},"peerDependencies":{"react":"*"}}`)
		writeFileAt(t, root, "package-lock.json", `{"lockfileVersion":3,"packages":{"":{"dependencies":{"ms":"^2.0.0"},"peerDependencies":{"react":"*"}}}}`)
		if d, err := LockDrift(Lock{Dir: root, File: "package-lock.json", Runner: "npm"}, root); err != nil || d != nil {
			t.Fatalf("npm peers must not be compared: %+v %v", d, err)
		}
	})
}

func TestLockRefreshCommand(t *testing.T) {
	root := t.TempDir()
	fe := filepath.Join(root, "frontends", "web")
	cases := []struct {
		name   string
		lock   Lock
		want   []string
		absent []string
	}{
		{"npm beside the manifest is pinned there", Lock{Dir: fe, File: "package-lock.json", Runner: "npm"},
			[]string{"npm install --package-lock-only", "--ignore-scripts", "--prefix " + fe}, nil},
		{"npm at a workspace root runs at the root", Lock{Dir: root, File: "package-lock.json", Runner: "npm"},
			[]string{"(cd " + root, "--package-lock-only"}, []string{"--prefix"}},
		{"pnpm", Lock{Dir: root, File: "pnpm-lock.yaml", Runner: "pnpm"},
			[]string{"pnpm install --lockfile-only --ignore-scripts --no-frozen-lockfile"}, nil},
	}
	for _, c := range cases {
		got := LockRefreshCommand(c.lock, fe)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q missing %q", c.name, got, w)
			}
		}
		for _, a := range c.absent {
			if strings.Contains(got, a) {
				t.Errorf("%s: %q must not contain %q", c.name, got, a)
			}
		}
	}
}

// fakeNPM puts an `npm` on PATH that records its args and cwd, then runs body.
func fakeNPM(t *testing.T, body string) (calls func() string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell fake npm")
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "calls.log")
	script := "#!/bin/sh\necho \"$PWD $*\" >> '" + log + "'\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		b, _ := os.ReadFile(log)
		return string(b)
	}
}

func TestRefreshLockRunsPackageManagerAndReportsFailure(t *testing.T) {
	root := t.TempDir()
	writeFileAt(t, root, "package.json", manifest("^0.9.0"))
	lock := Lock{Dir: root, File: "package-lock.json", Runner: "npm"}

	calls := fakeNPM(t, "exit 0")
	if err := RefreshLock(context.Background(), lock, root); err != nil {
		t.Fatal(err)
	}
	if got := calls(); !strings.Contains(got, "install --package-lock-only --ignore-scripts") {
		t.Fatalf("unexpected invocation: %q", got)
	}

	fakeNPM(t, "echo 'npm error code E404' >&2; exit 1")
	err := RefreshLock(context.Background(), lock, root)
	if err == nil || !strings.Contains(err.Error(), "E404") {
		t.Fatalf("a failed refresh must surface the package manager's output, got %v", err)
	}
}

// npm's --package-lock-only rewrites node_modules/.package-lock.json to the
// new lockfile's tree without installing it. RefreshLock puts the file back,
// content and mtime, so node_modules never claims a version it does not hold.
func TestRefreshLockKeepsNPMHiddenLockfileTruthful(t *testing.T) {
	root := t.TempDir()
	writeFileAt(t, root, "package.json", manifest("^0.12.0"))
	lock := Lock{Dir: root, File: "package-lock.json", Runner: "npm"}
	hidden := filepath.Join(root, "node_modules", ".package-lock.json")
	// What npm 10 does: the hidden lockfile now names the refreshed tree.
	fakeNPM(t, `mkdir -p node_modules && echo '{"claims":"0.12.0"}' > node_modules/.package-lock.json`)

	t.Run("an installed tree's record is restored", func(t *testing.T) {
		writeFileAt(t, root, "node_modules/.package-lock.json", `{"claims":"0.10.1"}`)
		old := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
		if err := os.Chtimes(hidden, old, old); err != nil {
			t.Fatal(err)
		}
		if err := RefreshLock(context.Background(), lock, root); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(hidden)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != `{"claims":"0.10.1"}` {
			t.Errorf("hidden lockfile = %s, want the installed tree's record back", got)
		}
		if info, _ := os.Stat(hidden); !info.ModTime().Equal(old) {
			t.Errorf("hidden lockfile mtime = %v, want %v: a newer stamp vouches for a tree nobody installed", info.ModTime(), old)
		}
	})

	t.Run("no installed tree, no record", func(t *testing.T) {
		if err := os.Remove(hidden); err != nil {
			t.Fatal(err)
		}
		if err := RefreshLock(context.Background(), lock, root); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(hidden); !os.IsNotExist(err) {
			t.Errorf("the refresh left a hidden lockfile behind where none existed: %v", err)
		}
	})
}

func TestUnpublishedVersion(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"pnpm", errors.New(" ERR_PNPM_NO_MATCHING_VERSION  No matching version found for " + runtimePkg + "@^0.99.0"), true},
		{"npm", errors.New("npm error code ETARGET\nnpm error notarget No matching version found for " + runtimePkg + "@^0.99.0."), true},
		{"another package", errors.New("ERR_PNPM_NO_MATCHING_VERSION No matching version found for react@^99"), false},
		{"unreachable registry", errors.New("npm error code ENOTFOUND registry.npmjs.org " + runtimePkg), false},
		{"nil", nil, false},
	} {
		if got := UnpublishedVersion(tc.err, runtimePkg); got != tc.want {
			t.Errorf("%s: UnpublishedVersion = %v, want %v", tc.name, got, tc.want)
		}
	}
}
