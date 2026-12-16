package scaffold

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/codegen"
	"github.com/reliant-labs/forge/internal/config"
	"github.com/reliant-labs/forge/internal/configproto"
	"github.com/reliant-labs/forge/internal/generator"
	"github.com/reliant-labs/forge/internal/templates"
)

// The identity splice finds its anchors in every env template forge ships, and
// writes what `forge project new --frontend` renders for a project with users.
func TestSpliceIdentityIntoEnvKCL_EveryScaffoldedEnv(t *testing.T) {
	for _, env := range []string{"dev", "staging", "prod"} {
		t.Run(env, func(t *testing.T) {
			in := renderNoFrontendEnv(t, scaffoldedEnvTemplate(env), env)
			if strings.Contains(in, "identity = ") || strings.Contains(in, "import ..identity") {
				t.Fatalf("precondition: a no-frontend %s env declares an identity", env)
			}
			out, status := spliceIdentityIntoEnvKCL(in, "acme", env)
			if status != frontendKCLApplied {
				t.Fatalf("splice did not apply (status %d): an anchor moved in the %s env template", status, env)
			}
			wants := []string{"import ..identity as idn\n"}
			if env == "dev" {
				wants = append(wants, `identity = idn.IDENTITY | {runtime = forge.IdentityOnHost {infra = "idp"}}`,
					`engine = "zitadel"`, `engine = "mailpit"`, `plugin.resolve_port("acme-dev-idp", 8080)`, "infra += [")
			} else {
				wants = append(wants, "identity = idn.IDENTITY\n")
			}
			for _, want := range wants {
				if !strings.Contains(out, want) {
					t.Errorf("%s: spliced env lacks %q:\n%s", env, want, out)
				}
			}
			if env == "dev" && strings.Index(out, "_idp_port =") > strings.Index(out, "_bundle = forge.Bundle") {
				t.Error("dev: the IdP port must be declared before the bundle that reads it")
			}
			if again, st := spliceIdentityIntoEnvKCL(out, "acme", env); st != frontendKCLAlreadyDeclared || again != out {
				t.Errorf("second splice must be a no-op, status %d", st)
			}
		})
	}
}

// An env that already declares an identity (the author's, or a project with
// users) is left byte-for-byte.
func TestSpliceIdentityIntoEnvKCL_KeepsAnExistingIdentity(t *testing.T) {
	in := renderNoFrontendEnv(t, scaffoldedEnvTemplate("staging"), "staging")
	in = strings.Replace(in, "    secret_provider = ", "    identity = mine.IDENTITY\n    secret_provider = ", 1)
	if out, st := spliceIdentityIntoEnvKCL(in, "acme", "staging"); st != frontendKCLAlreadyDeclared || out != in {
		t.Errorf("an env with its own identity was changed (status %d)", st)
	}
	// A commented-out example is not a declaration.
	commented := renderNoFrontendEnv(t, scaffoldedEnvTemplate("staging"), "staging")
	commented = strings.Replace(commented, "    secret_provider = ", "    # identity = idn.IDENTITY\n    secret_provider = ", 1)
	if _, st := spliceIdentityIntoEnvKCL(commented, "acme", "staging"); st != frontendKCLApplied {
		t.Errorf("a commented identity counted as declared (status %d)", st)
	}
}

// bornWithoutSignInProject writes the files `forge project new <name>` (no
// frontend) leaves that growSignInForNativeFrontend reads, plus any extra.
func bornWithoutSignInProject(t *testing.T, extra func(root string)) (root string, cfg *config.ProjectConfig) {
	t.Helper()
	root = withTempProject(t, freshServiceForgeYAML)
	markServiceProject(t, root)
	for _, env := range []string{"dev", "staging", "prod"} {
		dir := filepath.Join(root, "deploy", "kcl", env)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		body := renderNoFrontendEnv(t, scaffoldedEnvTemplate(env), env)
		if err := os.WriteFile(filepath.Join(dir, "main.k"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	layout := configproto.For("demo")
	data := layout.TemplateData("github.com/example/demo")
	data.NoSignIn = true
	body, err := templates.ProjectTemplates().Render("config.proto.tmpl", data)
	if err != nil {
		t.Fatal(err)
	}
	protoPath := filepath.Join(root, filepath.FromSlash(layout.RootPath()))
	if err := os.MkdirAll(filepath.Dir(protoPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(protoPath, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module github.com/example/demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if extra != nil {
		extra(root)
	}
	cfg, err = generator.ReadProjectConfig(filepath.Join(root, "forge.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return root, cfg
}

func serverInventory() codegen.Inventory {
	return codegen.Inventory{{Name: "api", Kind: config.ComponentKindServer}}
}

// A mobile frontend scaffolded into a project born without sign-in grows the
// broker's declarations, once.
func TestGrowSignInForNativeFrontend_GrowsAProjectBornWithoutSignIn(t *testing.T) {
	root, cfg := bornWithoutSignInProject(t, nil)
	if err := growSignInForNativeFrontend(root, cfg, serverInventory()); err != nil {
		t.Fatal(err)
	}
	if !config.DeclaresSignInConfigFields(root) {
		t.Error("the broker's config fields were not declared")
	}
	for _, rel := range []string{"deploy/kcl/identity.k", "idp-steps.yaml"} {
		if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
			t.Errorf("%s was not written: %v", rel, err)
		}
	}
	snapshot := map[string]string{}
	for _, rel := range []string{"deploy/kcl/dev/main.k", "deploy/kcl/staging/main.k", "deploy/kcl/prod/main.k", "deploy/kcl/identity.k", "idp-steps.yaml", configproto.For("demo").RootPath()} {
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		snapshot[rel] = string(b)
		if strings.HasSuffix(rel, "main.k") && !strings.Contains(string(b), "identity = idn.IDENTITY") {
			t.Errorf("%s declares no identity", rel)
		}
	}
	if err := growSignInForNativeFrontend(root, cfg, serverInventory()); err != nil {
		t.Fatal(err)
	}
	for rel, want := range snapshot {
		if b, _ := os.ReadFile(filepath.Join(root, rel)); string(b) != want {
			t.Errorf("a second run rewrote %s", rel)
		}
	}
}

// --auth-mode none, --disable sign_in, an issuer of the author's own, and a
// project that already has users each keep forge from adding a broker.
func TestGrowSignInForNativeFrontend_HonorsTheOptOuts(t *testing.T) {
	cases := []struct {
		name  string
		extra func(root string)
		// wantGrown is whether the project may get the broker; wantFiles is
		// whether the grown declarations may exist.
		wantGrown bool
	}{
		{"born without sign-in", nil, true},
		{"--disable sign_in", func(root string) {
			p := filepath.Join(root, "forge.yaml")
			b, _ := os.ReadFile(p)
			_ = os.WriteFile(p, append(b, []byte("features:\n  sign_in: false\n")...), 0o644)
		}, false},
		{"--auth-mode none", func(root string) {
			p := filepath.Join(root, "deploy", "kcl", "dev", "main.k")
			b, _ := os.ReadFile(p)
			_ = os.WriteFile(p, append(b, []byte("\n"+codegen.AuthNoneDeclaration+"\n")...), 0o644)
		}, false},
		{"own issuer", func(root string) {
			p := filepath.Join(root, "deploy", "kcl", "dev", "config.k")
			_ = os.WriteFile(p, []byte("app_config = {\n    jwt_issuer = \"https://tenant.example.auth0.com/\"\n}\n"), 0o644)
		}, false},
		{"already has users", func(root string) {
			if err := generator.ScaffoldIdentityKCL(root, "demo"); err != nil {
				panic(err)
			}
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, cfg := bornWithoutSignInProject(t, tc.extra)
			before, _ := os.ReadFile(filepath.Join(root, configproto.For("demo").RootPath()))
			if got := signInGrowthDeclined(root, cfg, serverInventory()) == ""; got != tc.wantGrown {
				t.Fatalf("may grow = %v, want %v", got, tc.wantGrown)
			}
			if err := growSignInForNativeFrontend(root, cfg, serverInventory()); err != nil {
				t.Fatal(err)
			}
			after, _ := os.ReadFile(filepath.Join(root, configproto.For("demo").RootPath()))
			if grew := string(before) != string(after); grew != tc.wantGrown {
				t.Errorf("config proto grew = %v, want %v", grew, tc.wantGrown)
			}
			if !tc.wantGrown && tc.name != "already has users" {
				for _, rel := range []string{"deploy/kcl/identity.k", "idp-steps.yaml"} {
					if _, err := os.Stat(filepath.Join(root, rel)); err == nil {
						t.Errorf("%s was written despite the opt-out", rel)
					}
				}
			}
			for _, env := range []string{"dev", "staging", "prod"} {
				if b, _ := os.ReadFile(filepath.Join(root, "deploy", "kcl", env, "main.k")); tc.name != "already has users" && strings.Contains(string(b), "identity = idn.IDENTITY") != tc.wantGrown {
					t.Errorf("%s env identity declared = %v, want %v", env, !tc.wantGrown, tc.wantGrown)
				}
			}
		})
	}
}
