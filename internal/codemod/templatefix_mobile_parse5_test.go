package codemod

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/generator"
	"github.com/reliant-labs/forge/internal/templates"
)

func TestTemplateFix_MobileJSDOMParse5(t *testing.T) {
	t.Parallel()
	const app = "frontends/mobile"
	const config = app + "/jest.config.cjs"

	render := func(t *testing.T, name string, workspaces bool) string {
		t.Helper()
		b, err := templates.FrontendTemplates().Render(name, templates.FrontendTemplateData{FrontendName: "mobile", Workspaces: workspaces})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	// oldConfig is the jest.config.cjs forge wrote before the transform.
	oldConfig := func(t *testing.T, workspaces bool) string {
		t.Helper()
		return oldify(t, render(t, mobileParse5Jest, workspaces), mobileParse5ListBlock(), mobileParse5OldList)
	}
	// rootSettings is the workspace root file as forge writes it today.
	rootSettings := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		if err := generator.WriteFrontendWorkspaceFilesForFrontend(dir, "fx", true, true); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(dir, "pnpm-workspace.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	appSettings := func(t *testing.T) (old, current string) {
		t.Helper()
		current = render(t, mobileParse5Settings, false)
		before, rest, found := strings.Cut(current, mobileParse5Pins)
		_, after, found2 := strings.Cut(rest, mobileParse5Builds)
		if !found || !found2 {
			t.Fatalf("the template moved:\n%s", current)
		}
		return before + mobileParse5Builds + after, current
	}

	// layout is one project shape: where the settings live, and what the
	// pair looked like before and looks like now.
	type layout struct {
		workspaces               bool
		settingsRel              string
		oldSettings, newSettings string
		oldConfig, newConfig     string
	}
	layouts := func(t *testing.T) map[string]layout {
		t.Helper()
		oldApp, newApp := appSettings(t)
		root := rootSettings(t)
		return map[string]layout{
			"workspace": {
				workspaces: true, settingsRel: "pnpm-workspace.yaml",
				oldSettings: oldify(t, root, mobileParse5Root, ""), newSettings: root,
				oldConfig: oldConfig(t, true), newConfig: render(t, mobileParse5Jest, true),
			},
			"standalone": {
				settingsRel: app + "/pnpm-workspace.yaml",
				oldSettings: oldApp, newSettings: newApp,
				oldConfig: oldConfig(t, false), newConfig: render(t, mobileParse5Jest, false),
			},
		}
	}
	project := func(t *testing.T, l layout, settings, jest string) string {
		t.Helper()
		dir := t.TempDir()
		tfWrite(t, dir, "go.mod", "module example.com/fx\n\ngo 1.24\n")
		tfWrite(t, dir, app+"/package.json", `{"devDependencies":{"jest-expo":"~58.0.18"},"dependencies":{"expo":"~58.0.0"}}`)
		tfWrite(t, dir, app+"/app.json", "{}\n")
		tfWrite(t, dir, l.settingsRel, settings)
		tfWrite(t, dir, config, jest)
		return dir
	}

	for label, l := range layouts(t) {
		t.Run(label+": an unedited pair converges", func(t *testing.T) {
			t.Parallel()
			dir := project(t, l, l.oldSettings, l.oldConfig)
			rep := runFix(t, dir, mobileParse5Fix, true)
			if got := tfRead(t, dir, l.settingsRel); got != l.newSettings {
				t.Fatalf("settings: %s", firstDiff(got, l.newSettings))
			}
			if got := tfRead(t, dir, config); got != l.newConfig {
				t.Fatalf("jest config: %s", firstDiff(got, l.newConfig))
			}
			if len(rep.Rewrites) != 2 || len(rep.Next) != 1 || !strings.Contains(rep.Next[0], "lockfile") {
				t.Fatalf("want two rewrites and the lockfile step, got %+v", rep)
			}
			if again := runFix(t, dir, mobileParse5Fix, true); again.Changed() || len(again.Next) != 0 {
				t.Fatalf("a second run must be a no-op, got %+v", again)
			}
		})

		custom := map[string][2]string{
			"an edited jest config":  {l.oldSettings, "module.exports = { preset: \"jest-expo\" };\n"},
			"an override of its own": {l.oldSettings + "\noverrides:\n  left-pad: ^1.0.0\n", l.oldConfig},
		}
		if l.workspaces {
			custom["an override of its own"] = [2]string{strings.Replace(l.oldSettings, mobileParse5Fflate, mobileParse5Fflate+"  left-pad: ^1.0.0\n", 1), l.oldConfig}
		}
		for edit, files := range custom {
			t.Run(label+": "+edit+" leaves both files and names both edits", func(t *testing.T) {
				t.Parallel()
				dir := project(t, l, files[0], files[1])
				next := expectNoRewrite(t, dir, mobileParse5Fix)
				if tfRead(t, dir, l.settingsRel) != files[0] || tfRead(t, dir, config) != files[1] {
					t.Fatal("a file changed")
				}
				if len(next) != 1 || !strings.Contains(next[0], "jsdom@26>parse5") || !strings.Contains(next[0], "parse5/|entities/") {
					t.Fatalf("want one note naming both edits, got %q", next)
				}
			})
		}

		t.Run(label+": a half already done is finished", func(t *testing.T) {
			t.Parallel()
			dir := project(t, l, l.newSettings, l.oldConfig)
			if rep := runFix(t, dir, mobileParse5Fix, true); len(rep.Rewrites) != 1 || tfRead(t, dir, config) != l.newConfig {
				t.Fatalf("got %+v", rep)
			}
		})

		t.Run(label+": another Expo SDK is left alone", func(t *testing.T) {
			t.Parallel()
			dir := project(t, l, l.oldSettings, l.oldConfig)
			tfWrite(t, dir, app+"/package.json", `{"devDependencies":{"jest-expo":"~52.0.0"},"dependencies":{"expo":"~52.0.0"}}`)
			if next := expectNoRewrite(t, dir, mobileParse5Fix); len(next) != 0 {
				t.Fatalf("got %q", next)
			}
		})
	}
}
