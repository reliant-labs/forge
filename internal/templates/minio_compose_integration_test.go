//go:build integration

package templates_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/reliant-labs/forge/internal/templates"
	"github.com/reliant-labs/forge/internal/testdocker"
	"github.com/reliant-labs/forge/internal/testhost"
)

// TestScaffoldedMinIOReconcilesAnonymousAccess brings up the GENERATED
// docker-compose.yml's `minio` the way `forge env up` does (the compose
// process env forge.minio_workload declares) with `uploads` public, stores an
// object, then restarts it with `uploads` declared private again. The data
// volume keeps the bucket and the object, and with them the anonymous policy
// MinIO stored: the start script must reconcile it, so the object that was
// anonymously readable is refused afterwards.
//
// Run: go test -tags integration -run TestScaffoldedMinIO -count=1 ./internal/templates/
func TestScaffoldedMinIOReconcilesAnonymousAccess(t *testing.T) {
	if testing.Short() {
		t.Skip("scaffolds a project and starts its MinIO compose service twice; runs in the integration lane")
	}
	// `docker compose version` answers without a daemon; `docker info` needs
	// one, and is bounded because a wedged daemon never answers it.
	probe, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if exec.CommandContext(probe, "docker", "info").Run() != nil || exec.Command("docker", "compose", "version").Run() != nil {
		testdocker.Unavailable(t, "no docker daemon (or no compose plugin) to start MinIO on")
	}

	root := scaffoldForRender(t, "shop", []string{"orders"}, "")
	// The scaffold declares no forge.Bucket, so its compose file carries no
	// `minio` (#3257). Render the one a project that declares a bucket is
	// handed: the same template, with object storage on.
	rendered, err := templates.ProjectTemplates().Render("docker-compose.yml.tmpl", struct {
		ProjectName     string
		HasFrontend     bool
		NoIdentity      bool
		NoObservability bool
		NoObjectStorage bool
		NoKeyValueStore bool
		NoMailCatcher   bool
	}{ProjectName: "shop", NoIdentity: true, NoKeyValueStore: true, NoMailCatcher: true})
	if err != nil {
		t.Fatalf("render docker-compose.yml.tmpl: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "docker-compose.yml"), rendered, 0o644); err != nil {
		t.Fatal(err)
	}
	// Pull the image first, with testhost's retries: compose pulls it once
	// with none, and the daemon losing a layer mid-extraction turned forge
	// main red at a8651d8e19fb (`failed to extract layer … failed to Lchown`).
	image := regexp.MustCompile(`(?m)^\s*image:\s*(\S*/minio\S*)\s*$`).FindSubmatch(rendered)
	if image == nil {
		t.Fatalf("the rendered compose file names no minio image:\n%s", rendered)
	}
	testhost.RequireImages(t, string(image[1]))
	project := "forge-minio-acl-" + strconv.Itoa(os.Getpid())
	// This run's own: MinIO listens on the host's loopback.
	password := rand.Text()
	files := []string{"-f", filepath.Join(root, "docker-compose.yml")}
	composeCmd := func(public string, args ...string) *exec.Cmd {
		cmd := exec.Command("docker", append(append([]string{"compose", "-p", project}, files...), args...)...)
		cmd.Dir = root
		cmd.Env = append(os.Environ(),
			// 0: docker binds a free port itself. One reserved here and
			// closed before compose bound it was taken in between on the
			// busy gate host (`address already in use` at b96fe7925c67).
			"MINIO_PORT=0",
			"MINIO_ROOT_USER=minioadmin",
			"MINIO_ROOT_PASSWORD="+password,
			"MINIO_BUCKETS=uploads",
			"MINIO_PUBLIC_BUCKETS="+public,
		)
		return cmd
	}
	compose := func(public string, args ...string) ([]byte, error) {
		return composeCmd(public, args...).CombinedOutput()
	}
	// Owner labels on every service's container, through an override file
	// beside the generated one (testdocker.ComposeLabels).
	services, err := composeCmd("", "config", "--services").Output()
	if err != nil {
		t.Fatalf("docker compose config --services: %v", err)
	}
	files = append(files, "-f", testdocker.ComposeLabels(t, "templates-minio", strings.Fields(string(services))...))
	t.Cleanup(func() { _, _ = compose("", "down", "--volumes", "--remove-orphans") })
	// up starts minio and returns the host address docker bound its S3 API
	// to: a recreated container gets a port of its own.
	up := func(public string) string {
		t.Helper()
		if out, err := compose(public, "up", "-d", "--force-recreate", "--wait", "--wait-timeout", "180", "minio"); err != nil {
			logs, _ := compose(public, "logs", "--tail", "40", "minio")
			t.Fatalf("docker compose up --wait minio (public %q): %v\n%s\n--- logs ---\n%s", public, err, out, logs)
		}
		out, err := compose(public, "port", "minio", "9000")
		if err != nil {
			t.Fatalf("docker compose port minio 9000: %v\n%s", err, out)
		}
		addr := strings.TrimSpace(string(out))
		if _, _, err := net.SplitHostPort(addr); err != nil {
			t.Fatalf("docker compose port minio 9000 = %q: %v", addr, err)
		}
		return addr
	}

	ctx := context.Background()
	var addr string
	anonymousGET := func() int {
		t.Helper()
		resp, err := http.Get("http://" + addr + "/uploads/a.txt")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	newAdmin := func() *minio.Client {
		t.Helper()
		admin, err := minio.New(addr, &minio.Options{
			Creds:  credentials.NewStaticV4("minioadmin", password, ""),
			Region: "us-east-1",
		})
		if err != nil {
			t.Fatal(err)
		}
		return admin
	}

	addr = up("uploads")
	admin := newAdmin()
	body := []byte("stored while public")
	if _, err := admin.PutObject(ctx, "uploads", "a.txt", bytes.NewReader(body), int64(len(body)), minio.PutObjectOptions{ContentType: "text/plain"}); err != nil {
		t.Fatal(err)
	}
	if code := anonymousGET(); code != http.StatusOK {
		t.Fatalf("anonymous GET of a public_read bucket's object = %d, want 200", code)
	}

	addr = up("")
	admin = newAdmin()
	if _, err := admin.StatObject(ctx, "uploads", "a.txt", minio.StatObjectOptions{}); err != nil {
		t.Fatalf("the object did not survive the restart (the volume should keep it): %v", err)
	}
	if code := anonymousGET(); code != http.StatusForbidden {
		t.Fatalf("anonymous GET after the bucket was declared private again = %d, want 403", code)
	}
}
