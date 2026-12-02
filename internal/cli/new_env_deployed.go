package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/reliant-labs/forge/internal/atomicfile"
	"github.com/reliant-labs/forge/internal/cliutil"
	"github.com/reliant-labs/forge/internal/config"
	"github.com/reliant-labs/forge/internal/generator"
	"github.com/reliant-labs/forge/internal/naming"
	"github.com/reliant-labs/forge/internal/templates"
)

// The --shape values of `forge env new`.
const (
	envShapeDeployed = "deployed"
	envShapeCopy     = "copy"
)

func validateEnvShape(shape string) error {
	switch shape {
	case "", envShapeDeployed, envShapeCopy:
		return nil
	}
	return cliutil.UserErr("forge env new", fmt.Sprintf("--shape %q", shape), "",
		"--shape deployed (the shape 'forge project new' gives staging and prod) or --shape copy (a copy of the --from env)")
}

// deployedEnvShape keeps the existing copy contract unless rendering a new
// deployed shape was explicitly requested.
func deployedEnvShape(shape string) (why string, deployed bool) {
	return "--shape deployed", shape == envShapeDeployed
}

// scaffoldDeployedEnv writes a new deployed env rendered from the project's
// tree (generator.RenderDeployedEnv), applies --bind to its bindings, and
// prints what to do next.
func scaffoldDeployedEnv(ctx context.Context, projectDir, kclDir, envDir, from, name, why string, binds []string) error {
	cfg, err := loadProjectConfigFrom(filepath.Join(projectDir, defaultProjectConfigFile))
	if err != nil {
		return cliutil.WrapUserErr("forge env new", "read forge.yaml", "", "", err)
	}
	if kind := cfg.EffectiveKind(); kind != config.ProjectKindService {
		return cliutil.UserErr("forge env new",
			fmt.Sprintf("the deployed env shape is a service project's; this project is --kind %s", kind), "",
			"pass --shape copy and --from an env to copy")
	}
	entities, _, err := renderKCLPure(ctx, projectDir, from)
	if err != nil {
		return cliutil.WrapUserErr("forge env new", "read source environment's frontend topology", "", "", err)
	}
	frontends := deployedFrontendTopology(entities.Frontends)
	files, err := generator.RenderDeployedEnv(projectDir, cfg, name, frontends...)
	if err != nil {
		return cliutil.WrapUserErr("forge env new", fmt.Sprintf("render env %s", name), "", "", err)
	}
	mainRel := filepath.Join(name, "main.k")
	for i, f := range files {
		if f.Rel != mainRel || len(binds) == 0 {
			continue
		}
		bound, err := bindEnvContent(projectDir, name, string(f.Content), binds)
		if err != nil {
			return err
		}
		files[i].Content = []byte(bound)
	}

	var written, kept []string
	for _, f := range files {
		dst := filepath.Join(kclDir, f.Rel)
		if f.Shared {
			if _, err := os.Stat(dst); err == nil {
				kept = append(kept, dst)
				continue
			}
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return fmt.Errorf("create %s: %w", filepath.Dir(dst), err)
		}
		if err := atomicfile.WriteFile(dst, f.Content, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", dst, err)
		}
		written = append(written, dst)
	}

	rel := func(p string) string { r, _ := filepath.Rel(projectDir, p); return r }
	fmt.Printf("Scaffolded environment %q in the deployed shape 'forge project new' gives staging and prod (%s):\n", name, why)
	for _, f := range written {
		fmt.Printf("  %s\n", rel(f))
	}
	for _, f := range kept {
		fmt.Printf("  %s (kept: the project's own)\n", rel(f))
	}
	fmt.Println("\nEvery workload binds hosted (Reliant cloud) unless --bind moved it; rebinding one is editing its line in `_workloads`.")
	if len(binds) > 0 {
		printHostedLeftovers(envDir, name, "the deployed shape declares")
	}
	placeholders := countPlaceholders(envDir)
	if placeholders > 0 {
		fmt.Printf("\n%d REPLACE_ME_* placeholder(s) need values before this env can deploy.\n", placeholders)
		fmt.Println("Each carries an inline '# check:' comment explaining what to set.")
	}

	n := Name()
	fmt.Println("\nNext steps:")
	step := 1
	if placeholders > 0 {
		fmt.Printf("  %d. Edit deploy/kcl/%s/main.k and replace every REPLACE_ME_* with the real value.\n", step, name)
		step++
	}
	fmt.Printf("  %d. Run '%s generate' to scaffold deploy/kcl/%s/config.k and the CI that deploys it.\n", step, n, name)
	fmt.Printf("  %d. Run '%s env render %s', then '%s env new %s --check'.\n", step+1, n, name, n, name)
	return nil
}

// deployedFrontendTopology preserves the source env's build declarations while
// leaving runtime selection to the new environment's binders.
func deployedFrontendTopology(frontends []FrontendEntity) []templates.EnvFrontend {
	out := make([]templates.EnvFrontend, 0, len(frontends))
	for _, f := range frontends {
		fe := templates.EnvFrontend{
			Name: f.Name, Ident: naming.KCLIdentifier(f.Name), Path: f.Path,
			Type: f.Type, PublicDir: f.PublicDir, Routes: f.Routes,
		}
		if f.Source != nil {
			fe.SourceRepo, fe.SourceRef, fe.SourceSubdir = f.Source.Repo, f.Source.Ref, f.Source.Subdir
		}
		out = append(out, fe)
	}
	return out
}

// printHostedLeftovers names the hosted declarations an env with --bind still
// carries when it binds no workload hosted (hostedLeftovers).
func printHostedLeftovers(envDir, name, origin string) {
	body, err := os.ReadFile(filepath.Join(envDir, "main.k"))
	if err != nil {
		return
	}
	if left := hostedLeftovers(string(body)); len(left) > 0 {
		fmt.Printf("\nnote: %s binds no workload hosted, but still declares the hosted parts %s: %s.\n"+
			"  They are published (and billed) on the control plane while no cluster workload reads them;\n"+
			"  a cluster workload reads DATABASE_URL from its namespace's Secret (deploy/kcl/base/env.k on_cluster).\n"+
			"  Remove them from deploy/kcl/%s/main.k unless you keep them on purpose.\n",
			name, origin, strings.Join(left, "; "), name)
	}
}
