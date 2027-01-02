//go:build e2e

package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/pkg/testkit"
)

// A web + mobile workspace whose web page calls a hook from @<scope>/hooks
// must build. pnpm links packages/hooks against its own React, so when the web
// app and the Expo app need different ones the Next bundle held two React
// Query instances: "No QueryClient set" at prerender, on a tree that
// typechecks.
func TestE2EWorkspaceNextAppCallsASharedHook(t *testing.T) {
	testkit.Slow(t, "installs a web + mobile workspace and runs next build")
	t.Parallel()
	requireTool(t, "go", "node", "pnpm")
	bin := buildforgeBinary(t)
	r := newMobileConsumerRunner(t)
	dir := t.TempDir()
	r.run(t, dir, bin, "project", "new", "onereact", "--mod", "example.com/onereact",
		"--frontend", "web", "--frontend-workspaces", "--auth-mode", "none", "--envs", "dev", "--harness", "none")
	project := filepath.Join(dir, "onereact")
	addCorpusForgePkgReplace(t, project)
	r.run(t, project, bin, "scaffold", "frontend", "mobile", "--kind", "mobile", "--auth-mode", "none")

	// The divergence must not depend on what the registry serves today: the
	// web app takes a React the Expo app's exact pin does not.
	web := filepath.Join(project, "frontends", "web")
	manifest := readFileE2E(t, filepath.Join(web, "package.json"))
	pinned := strings.NewReplacer(`"react": "^19.1.0"`, `"react": "19.2.9"`, `"react-dom": "^19.1.0"`, `"react-dom": "19.2.9"`).Replace(manifest)
	if pinned == manifest {
		t.Fatalf("web package.json no longer declares react ^19.1.0; update this pin:\n%s", manifest)
	}
	writeFileE2E(t, filepath.Join(web, "package.json"), pinned)
	writeFileE2E(t, filepath.Join(web, "src", "app", "shared-hook", "page.tsx"), `"use client";

import { useApiQuery } from "@onereact/hooks";

export default function SharedHookPage() {
  const query = useApiQuery(["shared-hook"], async () => "ready");
  return <p>{query.data ?? "pending"}</p>;
}
`)
	r.run(t, project, "pnpm", "install", "--no-frozen-lockfile")

	resolved := func(member string) string {
		t.Helper()
		real, err := filepath.EvalSymlinks(filepath.Join(project, filepath.FromSlash(member), "node_modules", "@tanstack", "react-query"))
		if err != nil {
			t.Fatal(err)
		}
		return real
	}
	if resolved("packages/hooks") == resolved("frontends/web") {
		t.Fatal("packages/hooks and the web app link the same React Query, so this fixture no longer reproduces the split")
	}

	r.run(t, web, "pnpm", "run", "build")
	r.run(t, web, "pnpm", "run", "typecheck")

	page := readFileE2E(t, filepath.Join(web, "out", "shared-hook.html"))
	if !strings.Contains(page, "<p>pending</p>") {
		t.Fatalf("the prerendered page did not render the hook's component:\n%s", page)
	}
	copies := 0
	err := filepath.WalkDir(filepath.Join(web, "out", "_next", "static"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".js" {
			return err
		}
		body, err := os.ReadFile(path)
		copies += strings.Count(string(body), "No QueryClient set")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if copies != 1 {
		t.Fatalf("the client bundle holds %d copies of React Query's provider lookup, want 1", copies)
	}
}
