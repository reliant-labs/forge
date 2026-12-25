package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/supabaseimport"
)

func TestSupabaseCronSQLIsPrivate(t *testing.T) {
	root := t.TempDir()
	jobs := []supabaseimport.CronJob{{Name: "nightly", Schedule: "0 3 * * *", Command: `SELECT net.http_post(headers := '{"Authorization":"Bearer sentinel-secret"}')`}}
	rep := &supabaseimport.Report{CronJobs: supabaseimport.SummarizeCronJobs(jobs)}
	run := importRun{root: root, cat: &supabaseimport.Catalog{CronJobs: jobs}, rep: rep}
	if err := run.write(context.Background(), io.Discard, map[string][]byte{}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, supabaseimport.CronCommandsPath)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "sentinel-secret") {
		t.Fatal("private artifact lost SQL")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("private artifact mode = %o", info.Mode().Perm())
	}
	rep.CompileLeft()
	if strings.Contains(rep.Markdown(), "sentinel-secret") {
		t.Fatal("public report leaked cron SQL")
	}
}
