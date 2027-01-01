package codemod

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/reliant-labs/forge/internal/atomicfile"
	"github.com/reliant-labs/forge/internal/checksums"
	"github.com/reliant-labs/forge/internal/frontenddeps"
	"github.com/reliant-labs/forge/internal/releasekey"
	"github.com/reliant-labs/forge/internal/templates"
)

// templatefix_mobile_parse5.go — an Expo app's test DOM takes a patched
// parse5.
//
// GHSA-wp8c-jm64-5g84 (high) is fixed in parse5 8.1.1 only, and jest-expo
// brings jsdom 26, which asks for parse5 7. The scaffold overrides that in the
// pnpm settings, and because parse5 8 is ESM only, has jest.config.cjs
// transform it. The two go together: the override alone breaks a test that
// imports jsdom. Both files are the project's from birth, so this makes both
// edits to an unedited pair, and neither otherwise.
//
// It is its own Run rather than a templateFix because that decides file by
// file.

const (
	mobileParse5Fix      = "mobile-jsdom-parse5"
	mobileParse5Jest     = "react-native/jest.config.cjs.tmpl"
	mobileParse5Settings = "react-native/pnpm-workspace.yaml.tmpl"
	// mobileParse5Entry marks pnpm settings that carry the override.
	mobileParse5Entry = `"jsdom@26>parse5"`
	// mobileParse5Fflate is the one override forge wrote in a workspace
	// root, and mobileParse5Root what it writes under it now.
	mobileParse5Fflate = "\noverrides:\n  \"@hyperdx/otel-web-session-recorder>fflate\": ^0.7.5\n"
	mobileParse5Root   = `  # parse5: GHSA-wp8c-jm64-5g84, fixed only in 8.1.1. The Expo app's tests get
  # jsdom 26 from jest-expo, which asks for parse5 7. Both are test-only.
  # parse5 8 is ESM only, so that app's jest.config.cjs transforms it. Drop
  # these two entries, and that, once jest-expo brings jsdom 27.4 or later.
  "jsdom@26>parse5": ^8.1.1
  "@types/jsdom@21>parse5": ^8.1.1
`
	// mobileParse5OldList is the transform list forge wrote.
	mobileParse5OldList = "const esmPackages =\n  \"@reliantlabs/forge-web-runtime/|@connectrpc/connect-web/|@bufbuild/protobuf/\";\n"
	mobileParse5Pins    = "# Transitive-only pins."
	mobileParse5Builds  = "# The dependencies whose install scripts may run."
)

var overridesKeyRE = regexp.MustCompile(`(?m)^["']?overrides["']?\s*:`)

func init() {
	register(Codemod{
		Name:    mobileParse5Fix,
		Version: releasekey.Next,
		Short:   "Give an Expo app's test DOM a patched parse5",
		Long: `Override parse5 to ^8.1.1 under jsdom 26 in the pnpm settings, and transform it
in the Expo app's jest.config.cjs.

jest-expo brings jsdom 26, which takes parse5 7: GHSA-wp8c-jm64-5g84 (high)
affects it, and "forge ci vuln-scan" fails on it. parse5 8 is ESM only, so the
override alone breaks a test that imports jsdom.

Both edits are made, to the app's own pnpm-workspace.yaml (the workspace root's
for a workspace project) and its jest.config.cjs, or neither is: if either file
has been changed from what forge wrote, both edits are listed instead. Refresh
the lockfile afterwards (pnpm install): a frozen install refuses the old one.`,
		Upgrade: true,
		Advise:  true,
		Scoped:  true,
		Run:     runMobileParse5,
	})
}

// mobileParse5Group is one pnpm settings file and the Expo apps that install
// under it.
type mobileParse5Group struct {
	settings string
	configs  []string
}

// mobileParse5Groups are the Expo apps whose jest-expo brings jsdom 26, by the
// settings file that governs their install.
func mobileParse5Groups(dir string) []mobileParse5Group {
	var out []mobileParse5Group
	at := map[string]int{}
	for _, app := range fixFrontendDirs(dir, "react-native") {
		if !declaresJestExpo58(filepath.Join(dir, filepath.FromSlash(app), "package.json")) {
			continue
		}
		settings := path.Join(app, "pnpm-workspace.yaml")
		if root := frontenddeps.PnpmMemberRoot(dir, app); root != "" {
			settings = path.Join(root, "pnpm-workspace.yaml")
		}
		i, ok := at[settings]
		if !ok {
			i = len(out)
			at[settings] = i
			out = append(out, mobileParse5Group{settings: settings})
		}
		out[i].configs = append(out[i].configs, path.Join(app, "jest.config.cjs"))
	}
	return out
}

func declaresJestExpo58(manifest string) bool {
	b, err := os.ReadFile(manifest)
	if err != nil {
		return false
	}
	var pkg struct {
		DevDependencies map[string]string `json:"devDependencies"`
		Dependencies    map[string]string `json:"dependencies"`
	}
	if json.Unmarshal(b, &pkg) != nil {
		return false
	}
	version := pkg.DevDependencies["jest-expo"]
	if version == "" {
		version = pkg.Dependencies["jest-expo"]
	}
	return strings.HasPrefix(strings.TrimLeft(version, "~^"), "58.")
}

// mobileParse5Edit is what one file of a group needs.
type mobileParse5Edit struct {
	rel, abs string
	mode     os.FileMode
	// out is the fixed content; nil with done set means nothing to do.
	out  []byte
	done bool
}

func runMobileParse5(dir string, opts Options) (Report, error) {
	var rep Report
	if !templateContains(templates.FrontendTemplates(), mobileParse5Settings, mobileParse5Entry)() {
		return rep, nil
	}
	groups := mobileParse5Groups(dir)
	if len(groups) == 0 {
		return rep, nil
	}
	cs, err := checksums.Load(dir)
	if err != nil {
		return rep, fmt.Errorf("read forge's ownership state: %w", err)
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return rep, err
	}
	for _, g := range groups {
		edits := make([]mobileParse5Edit, 0, len(g.configs)+1)
		// blocked: a file that needs an edit this cannot or may not make.
		blocked, advisable := false, ""
		for i, rel := range append([]string{g.settings}, g.configs...) {
			abs, info, err := templateFixFile(root, rel)
			if err != nil {
				return rep, err
			}
			if info == nil {
				blocked = true
				continue
			}
			src, err := os.ReadFile(abs)
			if err != nil {
				return rep, err
			}
			e := mobileParse5Edit{rel: rel, abs: abs, mode: info.Mode().Perm()}
			if i == 0 {
				e.out, e.done = fixParse5Settings(g.settings, src)
			} else {
				e.out, e.done = fixParse5JestConfig(src)
			}
			if e.done {
				continue
			}
			if !opts.Scope.Contains(rel) || cs.IsDisowned(rel) {
				blocked = true
				continue
			}
			if advisable == "" {
				advisable = rel
			}
			if e.out == nil {
				blocked = true
				continue
			}
			edits = append(edits, e)
		}
		if blocked {
			if advisable != "" {
				rep.Next = append(rep.Next, advisable+": the test DOM takes a parse5 that GHSA-wp8c-jm64-5g84 affects. Make BOTH edits, or neither: "+
					"in "+g.settings+" add the overrides \"jsdom@26>parse5\": ^8.1.1 and \"@types/jsdom@21>parse5\": ^8.1.1; "+
					"in "+strings.Join(g.configs, " and ")+" add parse5/|entities/ to the packages transformIgnorePatterns lets Jest transform. "+
					"Then refresh the lockfile (pnpm install)")
			}
			continue
		}
		for _, e := range edits {
			note := "transform parse5 8, which is ESM only"
			if e.rel == g.settings {
				note = "override jsdom 26's parse5 to the patched 8.1.1"
				rep.Next = append(rep.Next, e.rel+": refresh the lockfile and commit it (pnpm install): a frozen install refuses one made without the override")
			}
			rep.Rewrites = append(rep.Rewrites, e.rel+": "+note)
			if opts.Write {
				if err := atomicfile.WriteFile(e.abs, e.out, e.mode); err != nil {
					return rep, err
				}
			}
		}
	}
	return rep, nil
}

// fixParse5Settings adds the override to pnpm settings that still have the
// shape forge wrote: a workspace root whose only override is forge's, or an
// app's own file with no overrides at all.
func fixParse5Settings(rel string, src []byte) (out []byte, done bool) {
	text := string(src)
	if strings.Contains(text, mobileParse5Entry) {
		return nil, true
	}
	if rel == "pnpm-workspace.yaml" {
		before, after, found := strings.Cut(text, mobileParse5Fflate)
		// An indented line after it is another override of the project's.
		if !found || strings.HasPrefix(after, " ") || strings.Contains(text, "parse5") {
			return nil, false
		}
		return []byte(before + mobileParse5Fflate + mobileParse5Root + after), false
	}
	tmpl, err := templates.FrontendTemplates().Get(mobileParse5Settings)
	if err != nil {
		return nil, false
	}
	_, pins, found := strings.Cut(string(tmpl), mobileParse5Pins)
	if !found {
		return nil, false
	}
	pins, _, found = strings.Cut(pins, mobileParse5Builds)
	if !found || overridesKeyRE.MatchString(text) || strings.Count(text, mobileParse5Builds) != 1 {
		return nil, false
	}
	return []byte(strings.Replace(text, mobileParse5Builds, mobileParse5Pins+pins+mobileParse5Builds, 1)), false
}

// fixParse5JestConfig extends the transform list forge wrote with parse5 and
// the entities it imports.
func fixParse5JestConfig(src []byte) (out []byte, done bool) {
	text := string(src)
	if strings.Contains(text, "parse5/") {
		return nil, true
	}
	block := mobileParse5ListBlock()
	if block == "" || strings.Count(text, mobileParse5OldList) != 1 {
		return nil, false
	}
	return []byte(strings.Replace(text, mobileParse5OldList, block, 1)), false
}

// mobileParse5ListBlock is the transform list as the current scaffold writes
// it, with its comment, so the fix and the scaffold cannot drift apart.
func mobileParse5ListBlock() string {
	src, err := templates.FrontendTemplates().Get(mobileParse5Jest)
	if err != nil {
		return ""
	}
	text := string(src)
	start := strings.Index(text, "// parse5 and the entities it imports")
	end := strings.Index(text, "const transformIgnorePatterns")
	if start < 0 || end < start {
		return ""
	}
	return text[start:end]
}
