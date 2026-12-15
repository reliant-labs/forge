package obsdash

import (
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/reliant-labs/forge/internal/obsbackend/obstest"
)

// AlertClickHouse (exported for the obsdash_test package) is the ClickHouse container the SQL-on-ClickHouse tests run
// against: FORGE_ALERT_CLICKHOUSE names a running container with
// clickhouse-client (password "pw"). It skips under -short or when unset.
//
// The exporter's tables are created in it once per run (CREATE TABLE IF NOT
// EXISTS, from the schema pkg/obsbuiltin's and obsbackend's harnesses use), so
// a fresh `docker run -d --name ch -e CLICKHOUSE_PASSWORD=pw
// clickhouse/clickhouse-server` is enough: the seeds TRUNCATE and INSERT into
// those tables and no longer fail with UNKNOWN_TABLE on a container that is not
// the ClickStack gate's (forge bug 55d46080).
func AlertClickHouse(t *testing.T) string {
	t.Helper()
	container := os.Getenv("FORGE_ALERT_CLICKHOUSE")
	if testing.Short() || container == "" {
		t.Skip("needs a ClickHouse container; set FORGE_ALERT_CLICKHOUSE=<container>")
	}
	exporterTables.once.Do(func() {
		cmd := exec.Command("docker", "exec", "-i", container, "clickhouse-client", "--password", "pw", "--multiquery")
		cmd.Stdin = strings.NewReader(obstest.ExporterSchemaIfNotExists())
		if out, err := cmd.CombinedOutput(); err != nil {
			exporterTables.err = string(out) + err.Error()
		}
	})
	if exporterTables.err != "" {
		t.Fatalf("creating the exporter's tables in %s: %s", container, exporterTables.err)
	}
	return container
}

var exporterTables struct {
	once sync.Once
	err  string
}
