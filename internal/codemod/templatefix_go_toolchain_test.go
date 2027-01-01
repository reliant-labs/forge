package codemod

import (
	"testing"

	"github.com/reliant-labs/forge/internal/templates"
)

func TestTemplateFix_GoToolchain(t *testing.T) {
	t.Parallel()
	const name = "go-toolchain-patched"
	const mod = "module example.com/fx\n\ngo 1.27.3\n\nrequire example.com/dep v1.0.0\n"
	want := "module example.com/fx\n\ngo 1.27.3\n\ntoolchain " + templates.GoToolchain + "\n\nrequire example.com/dep v1.0.0\n"

	for _, rel := range []string{"go.mod", "gen/go.mod", "go.work"} {
		t.Run(rel, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			tfWrite(t, dir, rel, mod)
			assertConvergesIn(t, dir, name, rel, mod, want)
		})
	}

	for label, src := range map[string]string{
		"a go line that already asks as much": "module example.com/fx\n\ngo 1.27.5\n",
		"an older minor":                      "module example.com/fx\n\ngo 1.26.0\n",
		"a newer toolchain of their own":      "module example.com/fx\n\ngo 1.27.3\n\ntoolchain go1.28.0\n",
		"a toolchain that is not a release":   "module example.com/fx\n\ngo 1.27.3\n\ntoolchain default\n",
	} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			tfWrite(t, dir, "go.mod", src)
			if next := expectNoRewrite(t, dir, name); len(next) != 0 || tfRead(t, dir, "go.mod") != src {
				t.Fatalf("got %q", next)
			}
		})
	}

	t.Run("an older pinned toolchain is raised", func(t *testing.T) {
		t.Parallel()
		src := "module example.com/fx\n\ngo 1.27.3\n\ntoolchain go1.27.4\n\nrequire example.com/dep v1.0.0\n"
		dir := t.TempDir()
		tfWrite(t, dir, "go.mod", src)
		assertConvergesIn(t, dir, name, "go.mod", src, want)
	})

	t.Run("a Dockerfile that would not switch is named", func(t *testing.T) {
		t.Parallel()
		render, err := templates.ProjectTemplates().Render("Dockerfile.tmpl", struct {
			Name, GoVersion, DockerBuilderGoVersion, VersionVar string
			Binaries                                            []struct{ Dir string }
		}{Name: "demo", GoVersion: "1.27.3", DockerBuilderGoVersion: "1.27", Binaries: []struct{ Dir string }{{Dir: "demo"}}})
		if err != nil {
			t.Fatal(err)
		}
		for label, c := range map[string]struct {
			dockerfile string
			named      bool
		}{
			"the scaffold's":        {string(render), false},
			"without the line":      {"FROM golang:1.27.3-alpine AS builder\nRUN go build ./...\n", true},
			"not a Go image at all": {"FROM node:22-alpine\n", false},
		} {
			dir := t.TempDir()
			tfWrite(t, dir, "Dockerfile", c.dockerfile)
			next := expectNoRewrite(t, dir, name)
			if c.named != (len(next) == 1) || tfRead(t, dir, "Dockerfile") != c.dockerfile {
				t.Errorf("%s: got %q", label, next)
			}
		}
	})
}
