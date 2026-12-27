package frontenddeps

import (
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// PeerMismatchOnlyWarns reports whether the install of the frontend at dir
// still goes ahead when a direct dependency is not at the version a peer asks
// for. yarn and pnpm warn; npm refuses (ERESOLVE), and so does pnpm with
// strictPeerDependencies. It reads the files a project commits, looking no
// higher than stopAt, so every machine gets the same answer.
func PeerMismatchOnlyWarns(dir, stopAt string) bool {
	runner := PackageManager(dir, "")
	// A workspace member's lockfile is at the workspace root.
	if lock, ok := FindLock(dir, stopAt); ok && !sameDir(lock.Dir, dir) {
		runner = lock.Runner
	}
	switch runner {
	case "yarn":
		return true
	case "pnpm":
		return !pnpmStrictPeers(dir, stopAt)
	}
	return false
}

// pnpmStrictPeers reports whether dir, or a directory above it up to stopAt,
// turns strict peer dependencies on: pnpm-workspace.yaml (pnpm 10 on) or
// .npmrc (older releases).
func pnpmStrictPeers(dir, stopAt string) bool {
	d, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	stop, err := filepath.Abs(stopAt)
	if err != nil {
		return false
	}
	for {
		if body, err := os.ReadFile(filepath.Join(d, "pnpm-workspace.yaml")); err == nil {
			var ws struct {
				Strict bool `yaml:"strictPeerDependencies"`
			}
			if yaml.Unmarshal(body, &ws) == nil && ws.Strict {
				return true
			}
		}
		if body, err := os.ReadFile(filepath.Join(d, ".npmrc")); err == nil {
			for _, line := range strings.Split(string(body), "\n") {
				key, value, _ := strings.Cut(line, "=")
				if strings.TrimSpace(key) == "strict-peer-dependencies" && strings.TrimSpace(value) == "true" {
					return true
				}
			}
		}
		parent := filepath.Dir(d)
		if d == stop || parent == d {
			return false
		}
		d = parent
	}
}
