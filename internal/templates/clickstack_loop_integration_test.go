//go:build integration

package templates

import (
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/clickstack"
	"github.com/reliant-labs/forge/internal/testdocker"
	"github.com/reliant-labs/forge/internal/testhost"
)

// The provisioner loop's check for a running collector supervisor, run in the
// image it runs in against the real processes: found while the supervisor
// runs and while its entrypoint still seeds the schema, not found when only a
// command line that names it is there (the loop's own restart, this script).
// A check that misses the running one starts another beside it every 35s.
func TestClickstackLoopFindsTheRunningSupervisor(t *testing.T) {
	if testing.Short() || os.Getenv("RUN_CLICKSTACK_CONTRACT") != "1" {
		t.Skip("pulls the ClickStack image; set RUN_CLICKSTACK_CONTRACT=1 outside -short")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		testdocker.Unavailable(t, "docker unavailable: %v", err)
	}
	cf, _ := renderClickstackCompose(t)
	svc := cf.Services[clickstack.Service]
	m := regexp.MustCompile(`if ! (pgrep .*) >/dev/null; then`).FindStringSubmatch(strings.Join(svc.Entrypoint, "\n"))
	if m == nil {
		t.Fatalf("the entrypoint no longer asks pgrep for the supervisor:\n%s", strings.Join(svc.Entrypoint, "\n"))
	}
	testhost.RequireImages(t, svc.Image)

	script := `
found() { ` + strings.ReplaceAll(m[1], "$$", "$") + ` >/dev/null && echo "$1=yes" || echo "$1=no"; }
found nothing
printf 'A=1\0' | xargs -0 sh -c 'sleep 60; exec env "$@" /otel-entrypoint.sh /usr/local/bin/opampsupervisor' sh & sleep 1
found restart_line
mkdir /tmp/data; export OPAMP_SERVER_URL=http://127.0.0.1:4320
gomplate -f /etc/otel/supervisor.yaml.tmpl | sed 's#/etc/otel/supervisor-data/#/tmp/data/#; s#^agent:#agent:\n  bootstrap_timeout: 60s#' >/tmp/supervisor.yaml
/usr/local/bin/opampsupervisor --config /tmp/supervisor.yaml >/tmp/log 2>&1 & p=$!; sleep 1
kill -0 $p || cat /tmp/log
found supervisor
kill -9 $p; wait $p 2>/dev/null
found killed
sed 's#^set -e$#set -e; sleep 60#' /otel-entrypoint.sh >/tmp/e && cat /tmp/e >/otel-entrypoint.sh
/otel-entrypoint.sh /usr/local/bin/opampsupervisor & sleep 1
found seeding
`
	args := append([]string{"run", "--rm", "--init", "--user", "0", "--entrypoint", "sh"}, testdocker.Labels("templates-clickstack")...)
	out, err := exec.Command("docker", append(args, svc.Image, "-c", script)...).CombinedOutput()
	if err != nil {
		t.Fatalf("run the check in %s: %v\n%s", svc.Image, err, out)
	}
	for _, want := range []string{"nothing=no", "restart_line=no", "supervisor=yes", "killed=no", "seeding=yes"} {
		if !slices.Contains(strings.Fields(string(out)), want) {
			t.Errorf("%s: want %s, got:\n%s", m[1], want, out)
		}
	}
}
