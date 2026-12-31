package codemod

import (
	"regexp"
	"strings"

	"github.com/reliant-labs/forge/internal/releasekey"
	"github.com/reliant-labs/forge/internal/templates"
)

func init() {
	registerTemplateFix(templateFix{
		name:    "clickstack-bootstrap-timeout",
		version: releasekey.Next,
		short:   "Give the local ClickStack collector a minute to bootstrap on loaded machines",
		long: `Add the supervisor bootstrap timeout setup to an edited docker-compose.yml's
ClickStack wrapper, before it starts the image. Unrecognized wrappers are listed
with the setup to add by hand; other Compose customizations are preserved.`,
		candidates: globCandidates("docker-compose.yml"),
		ready:      templateContains(templates.ProjectTemplates(), "docker-compose.yml.tmpl", clickStackBootstrapSetup),
		tier2:      true,
		rewrite:    rewriteClickStackBootstrapTimeout,
	})
}

const clickStackBootstrapAnchor = "        FORGE_BIND\n        (\n          until curl -fs http://localhost:8000/health"

const clickStackBootstrapSetup = `        # The image's OpAMP supervisor gives the collector its default 3s to
        # start and connect back. On a loaded machine the collector takes
        # longer, every start fails the same way ("collector's OpAMP client
        # never connected to the Supervisor") and 4317/4318 never open. Give
        # it a minute. The container keeps its layer across restarts, so add
        # the line once.
        grep -q bootstrap_timeout /etc/otel/supervisor.yaml.tmpl ||
          sed -i 's/^agent:$$/agent:\n  bootstrap_timeout: 60s/' /etc/otel/supervisor.yaml.tmpl
`

var clickStackServiceKey = regexp.MustCompile(`(?m)^  ["']?clickstack["']?:[ \t]*(#.*)?$`)

func rewriteClickStackBootstrapTimeout(_ string, src []byte) (out []byte, note, next string) {
	const hint = "add the following setup to the ClickStack entrypoint before starting the image (preserve any custom supervisor settings):\n" + clickStackBootstrapSetup
	s := string(src)
	loc := clickStackServiceKey.FindStringIndex(s)
	if loc == nil {
		if strings.Contains(s, "clickhouse/clickstack-local:") {
			return nil, "", hint
		}
		return nil, "", ""
	}
	start := min(loc[1]+1, len(s))
	end := yamlBlockEnd(s, start, 2)
	block := s[start:end]
	if strings.Contains(block, clickStackBootstrapSetup) {
		return nil, "", ""
	}
	// A custom timeout or a wrapper we cannot place safely needs a human edit,
	// not a second setup that might conflict with the project's own settings.
	if strings.Contains(block, "bootstrap_timeout") || strings.Count(block, clickStackBootstrapAnchor) != 1 {
		return nil, "", hint
	}
	patched := strings.Replace(block, clickStackBootstrapAnchor, strings.Replace(clickStackBootstrapAnchor, "        (\n", clickStackBootstrapSetup+"        (\n", 1), 1)
	return []byte(s[:start] + patched + s[end:]), "give the ClickStack collector 60s to bootstrap", ""
}
