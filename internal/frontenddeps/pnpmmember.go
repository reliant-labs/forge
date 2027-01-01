package frontenddeps

import (
	"path/filepath"
)

// PnpmMemberRoot returns where the frontend at rel (project-relative) installs
// from when it is a member of a pnpm workspace the project tracks: the
// workspace's directory, project-relative and slash-separated ("." for the
// project root). That directory holds the one lockfile, so anything that names
// the frontend's lockfile by path (a CI cache key) must name it there. "" when
// the frontend installs on its own, beside its own lockfile.
//
// The membership is read from pnpm-workspace.yaml, not from where a lockfile
// is: a project being scaffolded has no lockfile yet.
func PnpmMemberRoot(projectDir, rel string) string {
	project, err := filepath.Abs(projectDir)
	if err != nil {
		return ""
	}
	member := filepath.Join(project, filepath.FromSlash(rel))
	root := WorkspaceInstallDir(member, project)
	if root == member || !fileExists(filepath.Join(root, "pnpm-workspace.yaml")) {
		return ""
	}
	// `sharedWorkspaceLockfile: false` keeps a lockfile per member.
	if fileExists(filepath.Join(member, "pnpm-lock.yaml")) && !fileExists(filepath.Join(root, "pnpm-lock.yaml")) {
		return ""
	}
	out, err := filepath.Rel(project, root)
	if err != nil {
		return ""
	}
	return filepath.ToSlash(out)
}
