package codemod

import (
	"bytes"
	"regexp"
	"slices"
	"strings"

	"github.com/reliant-labs/forge/internal/releasekey"
	"github.com/reliant-labs/forge/internal/templates"
)

// templatefix_dockerfile.go — the package upgrade in the runtime stages of a
// project's Dockerfile. A published alpine image trails the fixes in its own
// package repository, and a deploy is refused over a critical one, so the
// stages take them at build time.

const (
	apkUpgradeArg = "ARG FORGE_DATE"
	apkUpgradeRun = "RUN apk --no-cache upgrade"
)

func init() {
	registerTemplateFix(templateFix{
		name:    "dockerfile-apk-upgrade",
		version: releasekey.Next,
		short:   "Take Alpine's published package fixes when the image is built",
		long: `Add two lines to the runtime stages of the scaffolded Dockerfile, directly
below their FROM:

  ARG FORGE_DATE
  RUN apk --no-cache upgrade

The published alpine image can hold a package version whose fix is already in
Alpine's package repository. When that fix is for a critical vulnerability, a
deploy to an env with a delivery policy is refused. FORGE_DATE, the time of the
build, keeps docker from answering with an earlier build's upgrade.

This edits the root Dockerfile's debug, cover and production stages that start
FROM alpine:<tag>, whatever else you changed in the file. A stage that already
runs apk upgrade is left alone. An image built from another Alpine base, or from
a stage with another name, is listed with the lines to add; one that is not
built on Alpine, and a Dockerfile forge did not scaffold (it declares no ARG
FORGE_VERSION), are left alone.`,
		candidates: globCandidates("Dockerfile"),
		ready:      templateContains(templates.ProjectTemplates(), "Dockerfile.tmpl", "apk --no-cache upgrade"),
		tier2:      true,
		rewrite:    rewriteDockerfileAPKUpgrade,
	})
}

// scaffoldedAlpine matches the base forge scaffolds the runtime stages from. A
// digest or a build argument in it is the project's own choice of base.
var scaffoldedAlpine = regexp.MustCompile(`^alpine:[0-9][0-9.]*$`)

// apkUpgrade matches apk's upgrade command, and not apk add --upgrade, which
// upgrades only the packages it names.
var apkUpgrade = regexp.MustCompile(`\bapk\s(?:[^\n;&|]*\s)?upgrade\b`)

func rewriteDockerfileAPKUpgrade(_ string, src []byte) (out []byte, note, next string) {
	stages, scaffolded := dockerStages(src)
	if !scaffolded {
		return nil, "", ""
	}
	var fixed, left []string
	written := 0
	for i, st := range stages {
		runtime := slices.Contains([]string{"debug", "cover", "production"}, st.name)
		if !runtime && i != len(stages)-1 {
			continue // no image is built from it
		}
		alpine, upgrades := dockerStageBase(stages, i)
		if !alpine || upgrades {
			continue
		}
		stages[i].upgrades = true // for a later stage built from this one
		if !runtime || !scaffoldedAlpine.MatchString(st.image) || src[st.end-1] != '\n' {
			left = append(left, "`"+st.from+"`")
			continue
		}
		eol := "\n"
		if bytes.HasSuffix(src[:st.end], []byte("\r\n")) {
			eol = "\r\n"
		}
		out = append(out, src[written:st.end]...)
		out = append(out, apkUpgradeArg+eol+apkUpgradeRun+eol...)
		written = st.end
		fixed = append(fixed, st.name)
	}
	if len(left) > 0 {
		next = "add `" + apkUpgradeArg + "` and, below it, `" + apkUpgradeRun + "` directly below " + strings.Join(left, " and ") +
			", so the image takes Alpine's published package fixes"
	}
	if len(fixed) == 0 {
		return nil, "", next
	}
	return append(out, src[written:]...), "apk upgrade added to the stages " + strings.Join(fixed, ", "), next
}

// dockerStage is one stage of a Dockerfile.
type dockerStage struct {
	from        string // the FROM instruction as written, on one line
	image, name string // name is lowercased; "" when the stage has none
	end         int    // the offset just past the FROM
	upgrades    bool   // a RUN of this stage runs apk upgrade
}

// dockerStageBase follows the stages stage i is built from, and reports whether
// its image is named as an Alpine one and whether a stage on the way upgrades it.
func dockerStageBase(stages []dockerStage, i int) (alpine, upgrades bool) {
	for {
		st := stages[i]
		upgrades = upgrades || st.upgrades
		parent := -1
		for j := range stages[:i] {
			if stages[j].name != "" && strings.EqualFold(stages[j].name, st.image) {
				parent = j
			}
		}
		if parent < 0 {
			image := st.image[strings.LastIndex(st.image, "/")+1:]
			return strings.Contains(strings.ToLower(image), "alpine"), upgrades
		}
		i = parent // always earlier, so this ends
	}
}

// dockerHeredoc matches the opening of a here-document.
var dockerHeredoc = regexp.MustCompile(`<<-?["']?([A-Za-z_][A-Za-z0-9_]*)["']?`)

// dockerExecForm turns the exec form (RUN ["apk", "upgrade"]) into words.
var dockerExecForm = strings.NewReplacer(`"`, " ", ",", " ", "[", " ", "]", " ")

// dockerStages reads the stages of a Dockerfile, and whether forge scaffolded
// it: every version of forge's Dockerfile declares ARG FORGE_VERSION.
// Continuation lines and here-documents belong to their instruction, so no text
// inside one is taken for a FROM.
func dockerStages(src []byte) (stages []dockerStage, scaffolded bool) {
	lines := strings.SplitAfter(string(src), "\n")
	end := 0
	for i := 0; i < len(lines); i++ {
		end += len(lines[i])
		text := strings.TrimSpace(lines[i])
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		for strings.HasSuffix(text, `\`) && i+1 < len(lines) {
			i++
			end += len(lines[i])
			text = strings.TrimSuffix(text, `\`)
			if more := strings.TrimSpace(lines[i]); more != "" && !strings.HasPrefix(more, "#") {
				text += " " + more
			} else {
				text += `\` // a blank or comment line does not end the instruction
			}
		}
		fields := strings.Fields(text)
		switch strings.ToUpper(fields[0]) {
		case "ARG":
			for _, f := range fields[1:] {
				name, _, _ := strings.Cut(f, "=")
				scaffolded = scaffolded || name == "FORGE_VERSION"
			}
		case "FROM":
			args := slices.DeleteFunc(fields[1:], func(f string) bool { return strings.HasPrefix(f, "--") })
			if len(args) == 0 {
				continue
			}
			st := dockerStage{from: strings.Join(strings.Fields(text), " "), image: args[0], end: end}
			if len(args) >= 3 && strings.EqualFold(args[1], "AS") {
				st.name = strings.ToLower(args[2])
			}
			stages = append(stages, st)
		case "RUN", "COPY", "ADD":
			for _, m := range dockerHeredoc.FindAllStringSubmatch(text, -1) {
				stop := slices.IndexFunc(lines[i+1:], func(l string) bool { return strings.TrimSpace(l) == m[1] })
				if stop < 0 {
					continue // not a here-document
				}
				for _, l := range lines[i+1 : i+1+stop+1] {
					i++
					end += len(l)
					if l = strings.TrimSpace(l); !strings.HasPrefix(l, "#") {
						text += "\n" + l
					}
				}
			}
			if n := len(stages); n > 0 && strings.EqualFold(fields[0], "RUN") {
				stages[n-1].upgrades = stages[n-1].upgrades || apkUpgrade.MatchString(dockerExecForm.Replace(text))
			}
		}
	}
	return stages, scaffolded
}
