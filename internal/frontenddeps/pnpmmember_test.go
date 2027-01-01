package frontenddeps

import "testing"

func TestPnpmMemberRoot(t *testing.T) {
	t.Parallel()
	const workspace = "packages:\n  - \"packages/*\"\n  - \"frontends/*\"\n"
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"a frontend with no workspace installs on its own", nil, ""},
		{"a frontend that is its own workspace installs on its own", map[string]string{"frontends/web/pnpm-workspace.yaml": "overrides: {}\n"}, ""},
		{"a member installs from the workspace, lockfile or not", map[string]string{"pnpm-workspace.yaml": workspace}, "."},
		{"a leftover member lockfile does not hide the workspace's", map[string]string{"pnpm-workspace.yaml": workspace, "pnpm-lock.yaml": "", "frontends/web/pnpm-lock.yaml": ""}, "."},
		{"per-member lockfiles stay per member", map[string]string{"pnpm-workspace.yaml": workspace, "frontends/web/pnpm-lock.yaml": ""}, ""},
		{"a workspace that does not list the frontend", map[string]string{"pnpm-workspace.yaml": "packages:\n  - \"packages/*\"\n"}, ""},
		{"the dev bridge is not the project's workspace", map[string]string{"pnpm-workspace.yaml": PnpmBridgeMarker + "\n" + workspace}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFileAt(t, root, "frontends/web/package.json", "{}\n")
			for rel, content := range tc.files {
				writeFileAt(t, root, rel, content)
			}
			if got := PnpmMemberRoot(root, "frontends/web"); got != tc.want {
				t.Errorf("PnpmMemberRoot = %q, want %q", got, tc.want)
			}
		})
	}
}
