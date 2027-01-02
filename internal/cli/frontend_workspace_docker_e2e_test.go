//go:build e2e

package cli

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reliant-labs/forge/internal/testdocker"
)

// A workspace frontend's image builds from the PROJECT root, because its
// lockfile, workspace settings and shared packages live there. So the claim is
// about the whole generated project: scaffold it through the CLI, give it an
// entity (which is what makes the app import the shared hooks and protobuf
// packages), build the image with the command the Dockerfile documents, serve
// it, and read back what it holds.
//
// Every `output:` mode has its own runner stage, and the two that run Node
// depend on pnpm's symlinks surviving the copy, so each is built and served.
func TestE2ENightlyWorkspaceNextjsDockerImageServes(t *testing.T) {
	t.Parallel()
	requireTool(t, "docker", "npm", "pnpm", "buf")
	requireDockerDaemon(t)
	forge := buildforgeBinary(t)

	const (
		secret    = "FORGE_E2E_SECRET_MARKER"
		unrelated = "FORGE_E2E_UNRELATED_MARKER"
	)

	// One mode at a time: each image build is a whole `next build`.
	for _, mode := range []struct {
		output string
		port   string
	}{
		{"static", "8080"},
		{"standalone", "3000"},
		{"server", "3000"},
	} {
		t.Run(mode.output, func(t *testing.T) {
			dir := t.TempDir()
			runCmd(t, dir, forge, "project", "new", "shop", "--mod", "example.com/shop",
				"--service", "item", "--frontend", "web", "--frontend-workspaces", "--output", mode.output)
			project := filepath.Join(dir, "shop")
			proto := filepath.Join(project, "proto", "services", "item", "v1", "item.proto")
			body, err := os.ReadFile(proto)
			if err != nil {
				t.Fatal(err)
			}
			writeFileE2E(t, proto, string(body)+"\n// forge:entity\nmessage Item {\n  string name = 2;\n}\n")
			runCmd(t, project, forge, "scaffold")
			useCheckoutWebRuntimeInImage(t, project)

			// Files the image has no use for. Secrets must not even reach
			// the build; the rest must not reach the image that ships.
			writeFileE2E(t, filepath.Join(project, "secrets", "marker.yaml"), "TOKEN: "+secret+"\n")
			writeFileE2E(t, filepath.Join(project, ".env"), "TOKEN="+secret+"\n")
			writeFileE2E(t, filepath.Join(project, "frontends", "web", ".env.local"), "TOKEN="+secret+"\n")
			writeFileE2E(t, filepath.Join(project, "unrelated-marker.txt"), unrelated+"\n")
			writeFileE2E(t, filepath.Join(project, "internal", "unrelated-marker.txt"), unrelated+"\n")

			id := "forge-e2e-workspace-" + mode.output + "-" + strconv.Itoa(os.Getpid()) + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
			image, builder := id+":runner", id+":builder"
			t.Cleanup(func() {
				_ = exec.Command("docker", "rm", "-f", id).Run()
				_ = exec.Command("docker", "rmi", "-f", image, builder).Run()
			})
			for _, build := range [][]string{
				{"build", "-f", "frontends/web/Dockerfile", "-t", image, "."},
				{"build", "-f", "frontends/web/Dockerfile", "--target", "builder", "-t", builder, "."},
			} {
				if out, err := outputTimeout(project, 15*time.Minute, "docker", build...); err != nil {
					t.Fatalf("docker %s: %v\n%s", strings.Join(build, " "), err, outputTail(out, 60))
				}
			}
			// The builder holds the whole context, unrelated files included:
			// finding those is what proves the search for secrets searched.
			found, err := outputTimeout(project, 5*time.Minute, "docker", "run", "--rm", builder, "sh", "-c",
				"find /src -name node_modules -prune -o -type f -print0 | xargs -0 grep -lE '"+secret+"|"+unrelated+"' || true")
			if err != nil || !strings.Contains(found, "/src/unrelated-marker.txt") {
				t.Fatalf("search the builder stage: %v\n%s", err, found)
			}
			for _, file := range strings.Fields(found) {
				if !strings.HasSuffix(file, "unrelated-marker.txt") {
					t.Errorf("a secret reached the build context: %s", file)
				}
			}

			if out, err := exec.Command("docker", append(append([]string{"run", "-d", "--name", id, "-p", "127.0.0.1::" + mode.port},
				testdocker.Labels("cli-frontend-workspace")...), image)...).CombinedOutput(); err != nil {
				t.Fatalf("docker run: %v\n%s", err, out)
			}
			published, err := exec.Command("docker", "port", id, mode.port+"/tcp").Output()
			if err != nil {
				t.Fatalf("docker port: %v", err)
			}
			base := "http://" + strings.TrimSpace(strings.Split(string(published), "\n")[0])

			page := getWithRetry(t, base+"/items")
			chunk := regexp.MustCompile(`/_next/static/chunks/app/items/page-[a-z0-9]+\.js`).FindString(page)
			if chunk == "" {
				t.Fatalf("GET /items did not serve the entity's page:\n%s", outputTail(page, 5))
			}
			if !strings.Contains(page, "<title>web | shop</title>") {
				t.Errorf("GET /items is not the scaffolded app:\n%s", outputTail(page, 5))
			}
			getWithRetry(t, base+chunk)
			getWithRetry(t, base+"/robots.txt")

			assertImageHoldsOnlyTheFrontend(t, id, secret, unrelated)
		})
	}
}

// useCheckoutWebRuntimeInImage points the project's install at a tarball of
// THIS checkout's web-runtime, inside the build context. The corpus otherwise
// resolves it from a loopback registry (startNpmOverlayE2E), which a docker
// build cannot reach, and the published one may not have what this checkout's
// scaffold imports yet. The Dockerfile under test is not touched.
func useCheckoutWebRuntimeInImage(t *testing.T, project string) {
	t.Helper()
	root := findRepoRoot(t)
	if err := prebuildWebRuntime(root); err != nil {
		t.Fatalf("build web-runtime: %v", err)
	}
	if out, err := outputTimeout(filepath.Join(root, "web-runtime"), 5*time.Minute,
		"npm", "pack", "--ignore-scripts", "--pack-destination", project); err != nil {
		t.Fatalf("npm pack web-runtime: %v\n%s", err, out)
	}
	tarballs, err := filepath.Glob(filepath.Join(project, "*.tgz"))
	if err != nil || len(tarballs) != 1 {
		t.Fatalf("npm pack wrote %v (%v), want one tarball", tarballs, err)
	}
	workspace := filepath.Join(project, "pnpm-workspace.yaml")
	body, err := os.ReadFile(workspace)
	if err != nil {
		t.Fatal(err)
	}
	const overrides = "\noverrides:\n"
	if !bytes.Contains(body, []byte(overrides)) {
		t.Fatalf("pnpm-workspace.yaml has no overrides block:\n%s", body)
	}
	line := "  \"@reliantlabs/forge-web-runtime\": \"file:./" + filepath.Base(tarballs[0]) + "\"\n"
	writeFileE2E(t, workspace, strings.Replace(string(body), overrides, overrides+line, 1))
	if out, err := outputTimeout(project, 10*time.Minute, "pnpm", "install", "--lockfile-only", "--no-frozen-lockfile"); err != nil {
		t.Fatalf("pnpm install --lockfile-only: %v\n%s", err, outputTail(out, 40))
	}
}

// assertImageHoldsOnlyTheFrontend reads the container's filesystem: the
// repository-root context must not carry the repository into the image.
func assertImageHoldsOnlyTheFrontend(t *testing.T, container, secret, unrelated string) {
	t.Helper()
	export := exec.Command("docker", "export", container)
	stdout, err := export.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	export.Stderr = os.Stderr
	if err := export.Start(); err != nil {
		t.Fatal(err)
	}
	var app int
	for archive := tar.NewReader(stdout); ; {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		// Where the three runner stages put the application.
		name := header.Name
		if !strings.HasPrefix(name, "app/") && !strings.HasPrefix(name, "src/") && !strings.HasPrefix(name, "usr/share/nginx/") {
			continue
		}
		app++
		if strings.Contains(name, "node_modules/") {
			continue
		}
		base := path.Base(name)
		if strings.HasPrefix(base, ".env") || base == "forge.yaml" || base == "go.mod" || strings.HasSuffix(base, ".go") ||
			strings.Contains(name, "/secrets/") || strings.Contains(name, "/internal/") {
			t.Errorf("the image holds %s", name)
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		body, err := io.ReadAll(archive)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(body, []byte(secret)) || bytes.Contains(body, []byte(unrelated)) {
			t.Errorf("the image holds a planted marker in %s", name)
		}
	}
	if err := export.Wait(); err != nil {
		t.Fatalf("docker export: %v", err)
	}
	if app == 0 {
		t.Fatal("the exported image holds nothing where the runner stages put the app; the check covered nothing")
	}
}
