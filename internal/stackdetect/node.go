package stackdetect

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/reliant-labs/forge/internal/frontenddeps"
	"github.com/reliant-labs/forge/internal/linter/staticexport"
)

// packageJSON is the part of a package.json the detector reads.
type packageJSON struct {
	Name            string            `json:"name"`
	Main            string            `json:"main"`
	Scripts         map[string]string `json:"scripts"`
	Dependencies    map[string]string `json:"dependencies"`
	DevDependencies map[string]string `json:"devDependencies"`
	Workspaces      json.RawMessage   `json:"workspaces"`
}

func (p *packageJSON) has(deps ...string) bool {
	for _, d := range deps {
		if _, ok := p.Dependencies[d]; ok {
			return true
		}
		if _, ok := p.DevDependencies[d]; ok {
			return true
		}
	}
	return false
}

func (p *packageJSON) hasPrefix(prefix string) bool {
	for d := range p.Dependencies {
		if strings.HasPrefix(d, prefix) {
			return true
		}
	}
	for d := range p.DevDependencies {
		if strings.HasPrefix(d, prefix) {
			return true
		}
	}
	return false
}

// hasWorkspaces reports a package.json that declares workspaces (npm, yarn,
// pnpm's package.json form, bun).
func (p *packageJSON) hasWorkspaces() bool {
	w := strings.TrimSpace(string(p.Workspaces))
	return w != "" && w != "null" && w != "[]" && w != "{}"
}

var viteOutDirPattern = regexp.MustCompile(`outDir\s*:\s*['"]([^'"]+)['"]`)

var (
	astroConfigs     = []string{"astro.config.mjs", "astro.config.ts", "astro.config.js", "astro.config.mts", "astro.config.cjs"}
	nuxtConfigs      = []string{"nuxt.config.ts", "nuxt.config.js", "nuxt.config.mjs", "nuxt.config.mts"}
	viteConfigs      = []string{"vite.config.ts", "vite.config.js", "vite.config.mjs", "vite.config.mts", "vite.config.cjs", "vite.config.cts"}
	eleventyConfigs  = []string{"eleventy.config.js", "eleventy.config.mjs", "eleventy.config.cjs", "eleventy.config.ts", ".eleventy.js"}
	nextConfigsProbe = []string{"next.config.ts", "next.config.mts", "next.config.mjs", "next.config.js", "next.config.cjs"}
)

// nodeServerFrameworks are the dependencies that make a package an HTTP
// service, by display name.
var nodeServerFrameworks = []struct{ dep, name string }{
	{"express", "Express"}, {"fastify", "Fastify"}, {"koa", "Koa"}, {"hono", "Hono"}, {"@nestjs/core", "NestJS"},
}

func detectNode(s *scan) (Unit, bool, string) {
	pkg, hasManifest := readPackageJSON(s)
	if !hasManifest {
		// An Eleventy site can be a bare config with `npx @11ty/eleventy`.
		if cfg := s.first(eleventyConfigs...); cfg != "" {
			return eleventyUnit(s, &packageJSON{}, cfg), true, ""
		}
		return Unit{}, false, ""
	}
	if s.dir == "." && pkg.hasWorkspaces() {
		return Unit{}, false, "package.json at the root declares workspaces: a monorepo root, not a unit (its packages are found by directory)"
	}
	var u Unit
	switch {
	case pkg.has("next") || s.first(nextConfigsProbe...) != "":
		u = nextUnit(s, pkg)
	case pkg.has("astro") || s.first(astroConfigs...) != "":
		u = astroUnit(s, pkg)
	case pkg.has("@sveltejs/kit"):
		u = svelteKitUnit(s, pkg)
	case pkg.hasPrefix("@remix-run/"):
		u = remixUnit(s, pkg)
	case pkg.has("nuxt", "nuxt3") || s.first(nuxtConfigs...) != "":
		u = nuxtUnit(s, pkg)
	case pkg.has("@11ty/eleventy") || s.first(eleventyConfigs...) != "":
		u = eleventyUnit(s, pkg, s.first(eleventyConfigs...))
	case pkg.has("vite"):
		u = viteUnit(s, pkg)
	default:
		u = nodeServiceUnit(s, pkg)
	}
	u.Build.PackageManager = frontenddeps.PackageManager(s.abs, "")
	u.External = externalJS
	return u, true, ""
}

// readPackageJSON reads the directory's package.json. A file that does not
// parse still names a unit: it comes back empty.
func readPackageJSON(s *scan) (*packageJSON, bool) {
	if !s.file("package.json") {
		return nil, false
	}
	var pkg packageJSON
	if err := json.Unmarshal([]byte(s.read("package.json")), &pkg); err != nil {
		return &packageJSON{}, true
	}
	return &pkg, true
}

func jsLanguage(s *scan, pkg *packageJSON) string {
	if s.file("tsconfig.json") || pkg.has("typescript") {
		return "typescript"
	}
	return "javascript"
}

// newNodeUnit starts a unit for a package.json framework.
func newNodeUnit(s *scan, pkg *packageJSON, id, framework, what string) Unit {
	return s.unit("package.json", what, Stack{ID: id, Language: jsLanguage(s, pkg), Framework: framework})
}

const npmBuild = "npm run build"

// frontendBuild is forge's hosted static build for output: install, `npm run
// build` (always, whatever the package manager), publish the output
// directory (internal/deploytarget/staticstage.go).
func frontendBuild(frontendType, output, assetDir string) Build {
	return Build{Kind: BuildFrontend, Command: npmBuild, Output: output, FrontendType: frontendType, AssetDir: assetDir}
}

// shellBuild is the build forge suggests but does not run for the unit.
func shellBuild(pkg *packageJSON, output string) Build {
	if pkg.Scripts["build"] == "" {
		return Build{Kind: BuildNone, Output: output}
	}
	return Build{Kind: BuildShell, Command: npmBuild, Output: output}
}

// hostedFrontend says forge can publish the build as a forge.Frontend, when
// package.json has the `build` script forge runs.
func hostedFrontend(u *Unit, pkg *packageJSON, declaration string) {
	u.Runtime = Runtime{Kind: RuntimeStatic}
	if pkg.Scripts["build"] == "" {
		u.Runtime.Note = "package.json has no `build` script, and forge's static build runs `npm run build`: add one, then declare it as " + declaration
		return
	}
	u.Runtime.Hosted = true
	u.Runtime.Note = "bind " + declaration + " to forge.OnHosted in deploy/kcl and Reliant Cloud hosts the build (forge skill load deploy/static-site)"
}

// unverifiedStatic is the runtime of a static site built by a framework forge
// has no support for. forge's hosted static build is generic (install, `npm
// run build`, publish a directory) but only a Next.js static export and a
// Vite app are exercised, so nothing here is claimed as hosted.
func unverifiedStatic(framework string) Runtime {
	return Runtime{
		Kind: RuntimeStatic,
		Note: fmt.Sprintf("a static site, but %s is not a framework forge hosts zero-config: forge's static build publishes a Next.js static export or a Vite app. forge's build step is generic (install, `npm run build`, publish a directory) and nothing exercises it for %s", framework, framework),
	}
}

var nextOutputStandalone = regexp.MustCompile(`\boutput\s*:\s*[^,}\n]*["'` + "`" + `]standalone["'` + "`" + `]`)

func nextUnit(s *scan, pkg *packageJSON) Unit {
	cfgFile, exports := staticexport.NextConfigExport(s.abs)
	if exports {
		u := newNodeUnit(s, pkg, "nextjs-static", "Next.js (static export)", "a Next.js app that builds a static export (output: \"export\")")
		u.Build = frontendBuild("nextjs", "out", "_next/static")
		hostedFrontend(&u, pkg, `forge.Frontend {type = "nextjs", public_dir = "out"}`)
		return u
	}
	u := newNodeUnit(s, pkg, "nextjs", "Next.js (server)", "a Next.js server app")
	u.Build = shellBuild(pkg, ".next")
	u.Runtime = Runtime{Kind: RuntimeService, Note: "a Next.js server is a process: add a Dockerfile and forge builds and hosts it, or set `output: \"export\"` in next.config for a static site"}
	if cfgFile == "" {
		u.Notes = append(u.Notes, "no next.config: Next.js defaults to a server build")
	} else if nextOutputStandalone.MatchString(s.read(cfgFile)) {
		u.Notes = append(u.Notes, "next.config sets output: \"standalone\": the server is .next/standalone/server.js")
	}
	setStart(&u, s, pkg, "npx next start", 3000)
	return u
}

func astroUnit(s *scan, pkg *packageJSON) Unit {
	cfg := s.read(s.first(astroConfigs...))
	adapter := ""
	for _, a := range []string{"@astrojs/node", "@astrojs/vercel", "@astrojs/netlify", "@astrojs/cloudflare", "@astrojs/deno"} {
		if pkg.has(a) {
			adapter = a
			break
		}
	}
	u := newNodeUnit(s, pkg, "astro", "Astro", "an Astro site")
	if adapter == "" && !regexp.MustCompile(`\boutput\s*:\s*["']server["']`).MatchString(cfg) {
		u.What = "an Astro static site"
		u.Build = Build{Kind: BuildShell, Command: npmBuild, Output: "dist"}
		if pkg.Scripts["build"] == "" {
			u.Build = Build{Kind: BuildNone, Output: "dist"}
		}
		u.Runtime = unverifiedStatic("Astro")
		return u
	}
	u.What = "an Astro site with a server adapter"
	u.Build = shellBuild(pkg, "dist")
	u.Runtime = Runtime{Kind: RuntimeService, Note: "an Astro server is a process: add a Dockerfile and forge builds and hosts it"}
	if adapter == "@astrojs/node" {
		setStart(&u, s, pkg, "node ./dist/server/entry.mjs", 4321)
		return u
	}
	if adapter != "" {
		u.Notes = append(u.Notes, adapter+" targets a hosting platform, not a long-running process: there is no start command to suggest")
	}
	return u
}

func svelteKitUnit(s *scan, pkg *packageJSON) Unit {
	u := newNodeUnit(s, pkg, "sveltekit", "SvelteKit", "a SvelteKit app")
	switch {
	case pkg.has("@sveltejs/adapter-static"):
		u.What = "a SvelteKit app with adapter-static (a static site)"
		u.Build = Build{Kind: BuildShell, Command: npmBuild, Output: "build"}
		if pkg.Scripts["build"] == "" {
			u.Build = Build{Kind: BuildNone, Output: "build"}
		}
		u.Runtime = unverifiedStatic("SvelteKit")
		u.Runtime.Note += "; forge's Vite lint lane also rejects public_dir \"build\" for it (static-export-vite-out-dir), because SvelteKit's `vite build` reports outDir \"dist\""
	case pkg.has("@sveltejs/adapter-node"):
		u.What = "a SvelteKit app with adapter-node"
		u.Build = shellBuild(pkg, "build")
		u.Runtime = Runtime{Kind: RuntimeService, Note: "a SvelteKit server is a process: add a Dockerfile and forge builds and hosts it"}
		u.Runtime.Start, u.Runtime.StartSource = "node build", StartGuess
		u.Runtime.Port, u.Runtime.PortSource = 3000, PortGuess
	default:
		u.What = "a SvelteKit app (adapter-auto or none)"
		u.Build = shellBuild(pkg, ".svelte-kit")
		u.Runtime = Runtime{Kind: RuntimeService, Note: "adapter-auto picks a hosting platform at build time and builds nothing runnable on a plain host: choose adapter-static for a static site, or adapter-node and add a Dockerfile"}
	}
	return u
}

func remixUnit(s *scan, pkg *packageJSON) Unit {
	u := newNodeUnit(s, pkg, "remix", "Remix", "a Remix app")
	u.Build = shellBuild(pkg, "build")
	u.Runtime = Runtime{Kind: RuntimeService, Note: "a Remix server is a process: add a Dockerfile and forge builds and hosts it"}
	setStart(&u, s, pkg, "npx remix-serve ./build/server/index.js", 3000)
	return u
}

var nuxtStaticBuild = regexp.MustCompile(`\b(nuxt|nuxi)\s+generate\b|--prerender\b`)

func nuxtUnit(s *scan, pkg *packageJSON) Unit {
	u := newNodeUnit(s, pkg, "nuxt", "Nuxt", "a Nuxt app")
	if nuxtStaticBuild.MatchString(pkg.Scripts["build"]) || nuxtStaticBuild.MatchString(pkg.Scripts["generate"]) {
		u.What = "a Nuxt static site (nuxt generate)"
		cmd := npmBuild
		if !nuxtStaticBuild.MatchString(pkg.Scripts["build"]) {
			cmd = "npm run generate"
		}
		u.Build = Build{Kind: BuildShell, Command: cmd, Output: ".output/public"}
		u.Runtime = unverifiedStatic("Nuxt")
		return u
	}
	u.Build = shellBuild(pkg, ".output")
	u.Runtime = Runtime{Kind: RuntimeService, Note: "a Nuxt server is a process: add a Dockerfile and forge builds and hosts it, or build it with `nuxt generate` for a static site"}
	u.Runtime.Start, u.Runtime.StartSource = "node .output/server/index.mjs", StartGuess
	u.Runtime.Port, u.Runtime.PortSource = 3000, PortGuess
	return u
}

var eleventyOutput = regexp.MustCompile(`\boutput\s*:\s*["']([^"']+)["']`)

func eleventyUnit(s *scan, pkg *packageJSON, cfgFile string) Unit {
	u := s.unit("package.json", "an Eleventy site", Stack{ID: "eleventy", Language: jsLanguage(s, pkg), Framework: "Eleventy"})
	if !s.file("package.json") {
		u.Marker = s.rel(cfgFile)
	}
	output := "_site"
	if cfgFile != "" {
		if m := eleventyOutput.FindStringSubmatch(s.read(cfgFile)); m != nil {
			output = path.Clean(m[1])
		}
	}
	u.Build = Build{Kind: BuildShell, Command: "npx @11ty/eleventy", Output: output}
	if pkg.Scripts["build"] != "" {
		u.Build.Command = npmBuild
	}
	u.Runtime = unverifiedStatic("Eleventy")
	return u
}

func viteUnit(s *scan, pkg *packageJSON) Unit {
	u := newNodeUnit(s, pkg, "vite", "Vite", "a Vite app")
	output := "dist"
	if cfg := s.first(viteConfigs...); cfg != "" {
		if m := viteOutDirPattern.FindStringSubmatch(s.read(cfg)); m != nil {
			output = path.Clean(m[1])
		}
	}
	u.Build = frontendBuild("vite", output, "assets")
	decl := `forge.Frontend {type = "vite"}`
	if output != "dist" {
		decl = fmt.Sprintf(`forge.Frontend {type = "vite", public_dir = %q}`, output)
	}
	hostedFrontend(&u, pkg, decl)
	if cfg := s.first(viteConfigs...); cfg != "" && output == "dist" && strings.Contains(s.read(cfg), "outDir") {
		u.Notes = append(u.Notes, cfg+" sets outDir, but not as a string literal forge reads: check that public_dir names the directory the build writes")
	}
	return u
}

func nodeServiceUnit(s *scan, pkg *packageJSON) Unit {
	for _, fw := range nodeServerFrameworks {
		if pkg.has(fw.dep) {
			u := newNodeUnit(s, pkg, "node", fw.name, "a Node.js service ("+fw.name+")")
			u.Build = shellBuild(pkg, "")
			u.Runtime = Runtime{Kind: RuntimeService, Note: "forge builds and hosts a service from a Dockerfile: add one"}
			setStart(&u, s, pkg, "", 3000)
			return u
		}
	}
	u := newNodeUnit(s, pkg, "node", "Node.js", "a Node.js app")
	u.Build = shellBuild(pkg, "")
	u.Runtime = Runtime{Kind: RuntimeService, Note: "no web framework recognized; forge builds and hosts a service from a Dockerfile: add one"}
	setStart(&u, s, pkg, "", 0)
	return u
}

// setStart fills a Node unit's start command and port. The start command is
// package.json's `start` script (detected), else `main` (detected), else
// fallback (a guess; "" for none). The port is one the start script binds, else
// the framework's conventional port (a guess; 0 for none).
func setStart(u *Unit, s *scan, pkg *packageJSON, fallback string, guessPort int) {
	switch {
	case pkg.Scripts["start"] != "":
		u.Runtime.Start, u.Runtime.StartSource = "npm start", StartPackageScript
		if p := portInCommand(pkg.Scripts["start"]); p > 0 {
			u.Runtime.Port, u.Runtime.PortSource = p, StartPackageScript
		}
	case pkg.Main != "":
		u.Runtime.Start, u.Runtime.StartSource = "node "+pkg.Main, StartPackageMain
	case fallback != "":
		u.Runtime.Start, u.Runtime.StartSource = fallback, StartGuess
	}
	if u.Runtime.Port == 0 && guessPort > 0 {
		u.Runtime.Port, u.Runtime.PortSource = guessPort, PortGuess
	}
}

var cmdPortFlag = regexp.MustCompile(`(?:--port[= ]|-p |--bind[= ](?:[0-9.]*):|-b (?:[0-9.]*):|\b0\.0\.0\.0:|\blocalhost:)(\d{2,5})\b`)

// portInCommand is the port a start command binds explicitly, 0 when none.
func portInCommand(cmd string) int {
	m := cmdPortFlag.FindStringSubmatch(cmd)
	if m == nil {
		return 0
	}
	var p int
	if _, err := fmt.Sscanf(m[1], "%d", &p); err != nil || p <= 0 || p > 65535 {
		return 0
	}
	return p
}
