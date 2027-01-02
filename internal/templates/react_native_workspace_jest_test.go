package templates

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// packages/api is generated with import_extension=.js, so its files import
// each other as "./x_pb.js" while only x_pb.ts exists. A test that reaches
// them through packages/hooks fails to load unless Jest is told the same.
func TestWorkspaceJestConfigResolvesGeneratedJSImports(t *testing.T) {
	t.Parallel()
	render := func(workspaces bool) string {
		b, err := FrontendTemplates().Render("react-native/jest.config.cjs.tmpl", FrontendTemplateData{Workspaces: workspaces})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	config := render(true)
	m := regexp.MustCompile(`moduleNameMapper: \{ "([^"]+)": "\$1" \},`).FindStringSubmatch(config)
	if m == nil {
		t.Fatalf("workspace jest.config.cjs maps no module names:\n%s", config)
	}
	// The key is a JavaScript string literal: its backslashes are doubled.
	mapper := regexp.MustCompile(strings.ReplaceAll(m[1], `\\`, `\`))
	for name, want := range map[string]string{
		"../../../forge/v1/forge_pb.js": "../../../forge/v1/forge_pb",
		"./item_pb.js":                  "./item_pb",
		// Nothing but a relative generated import is touched.
		"./index.js":                       "",
		"@bufbuild/protobuf/wkt/any_pb.js": "",
		"../../../forge/v1/forge_pb":       "",
		"./item_pb.json":                   "",
	} {
		got := ""
		if match := mapper.FindStringSubmatch(name); match != nil {
			got = match[1]
		}
		if got != want {
			t.Errorf("%q maps to %q, want %q", name, got, want)
		}
	}
	if strings.Contains(render(false), "moduleNameMapper") {
		t.Error("a project without workspaces must keep its jest.config.cjs")
	}

	// What JavaScript reads is what was tested above.
	if testing.Short() {
		return
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	script := `const vm = require('vm'), assert = require('assert');
const sandbox = {module:{exports:{}}, require:()=>({transformIgnorePatterns:[]})};
vm.runInNewContext(process.argv[1], sandbox);
const [[pattern, target]] = Object.entries(sandbox.module.exports.moduleNameMapper);
assert.equal('../../../forge/v1/forge_pb.js'.replace(new RegExp(pattern), target), '../../../forge/v1/forge_pb');
assert(!new RegExp(pattern).test('./index.js'));
`
	if out, err := exec.Command(node, "-e", script, config).CombinedOutput(); err != nil {
		t.Fatalf("module mapper: %v\n%s", err, out)
	}
}
