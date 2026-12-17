package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/reliant-labs/forge/internal/config"
	"github.com/reliant-labs/forge/pkg/dbanalyze"
)

var adviseIgnoreEntry = config.DatabaseAdvisorIgnore{Rule: dbanalyze.RuleAdviseUnusedIndex, Relation: "orders_created_at_idx", Reason: "the month-end report reads it", Until: "2027-03-31"}

const adviseIgnoreLiteral = `forge.DatabaseAdvisorIgnore {rule = "db-advise-unused-index", relation = "orders_created_at_idx", reason = "the month-end report reads it", until = "2027-03-31"}`

func TestAdvisorIgnoreInKCL(t *testing.T) {
	for _, tc := range []struct {
		name, src, want string
		n               int
	}{
		{
			name: "a database with no advisor gains one",
			src: `import forge

db = forge.ManagedDatabase {
    name = "app"
    migrations = forge.DatabaseMigrations {}
}
`,
			want: `import forge

db = forge.ManagedDatabase {
    name = "app"
    migrations = forge.DatabaseMigrations {}
    advisor = forge.DatabaseAdvisor {ignore = [` + adviseIgnoreLiteral + `]}
}
`,
			n: 1,
		},
		{
			name: "an advisor with no ignore gains the list",
			src: `import forge

db = forge.ExternalDatabase {
    name = "app"
    advisor = forge.DatabaseAdvisor {
        slow_query_mean_ms = 250
    }
}
`,
			want: `import forge

db = forge.ExternalDatabase {
    name = "app"
    advisor = forge.DatabaseAdvisor {
        slow_query_mean_ms = 250
        ignore = [` + adviseIgnoreLiteral + `]
    }
}
`,
			n: 1,
		},
		{
			name: "the ignore list gains an element; another database is left alone",
			src: `import forge

a = forge.ManagedDatabase {
    name = "app"
    advisor = forge.DatabaseAdvisor {
        ignore = [
            forge.DatabaseAdvisorIgnore {rule = "db-advise-bloat", relation = "events", reason = "pruned nightly"}
        ]
    }
}
b = forge.ManagedDatabase {name = "ledger"}
`,
			want: `import forge

a = forge.ManagedDatabase {
    name = "app"
    advisor = forge.DatabaseAdvisor {
        ignore = [
            forge.DatabaseAdvisorIgnore {rule = "db-advise-bloat", relation = "events", reason = "pruned nightly"}
            ` + adviseIgnoreLiteral + `
        ]
    }
}
b = forge.ManagedDatabase {name = "ledger"}
`,
			n: 1,
		},
		{
			name: "an entry of the same rule and relation is replaced",
			src: `import forge as f

db = f.Database {name = "app", advisor = f.DatabaseAdvisor {ignore = [f.DatabaseAdvisorIgnore {rule = "db-advise-unused-index", relation = "public.orders_created_at_idx", reason = "old"}]}}
`,
			want: `import forge as f

db = f.Database {name = "app", advisor = f.DatabaseAdvisor {ignore = [` + strings.Replace(adviseIgnoreLiteral, "forge.", "f.", 1) + `]}}
`,
			n: 1,
		},
		{
			name: "two envs' declarations in one file both gain it",
			src: `import forge

dev = forge.ManagedDatabase {name = "app"}
prod = forge.ManagedDatabase {name = "app"}
`,
			want: `import forge

dev = forge.ManagedDatabase {name = "app", advisor = forge.DatabaseAdvisor {ignore = [` + adviseIgnoreLiteral + `]}}
prod = forge.ManagedDatabase {name = "app", advisor = forge.DatabaseAdvisor {ignore = [` + adviseIgnoreLiteral + `]}}
`,
			n: 2,
		},
		{
			name: "another module's ManagedDatabase is not a forge declaration",
			src: `import forge.tiers as tiers

x = tiers.ManagedDatabase {name = "app"}
`,
			want: `import forge.tiers as tiers

x = tiers.ManagedDatabase {name = "app"}
`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := advisorIgnoreEdit{database: "app", entry: adviseIgnoreEntry}
			got, n, err := e.apply(tc.src)
			if err != nil {
				t.Fatalf("apply: %v", err)
			}
			if got != tc.want || n != tc.n {
				t.Errorf("got (%d):\n%s\nwant (%d):\n%s", n, got, tc.n, tc.want)
			}
			// Running it again changes nothing.
			again, _, err := e.apply(got)
			if err != nil || again != got {
				t.Errorf("not idempotent: %v\n%s", err, again)
			}
		})
	}
}

func TestAdvisorIgnoreInKCLFailsClosed(t *testing.T) {
	for name, src := range map[string]string{
		"computed advisor": `import forge

ADV = forge.DatabaseAdvisor {}
db = forge.ManagedDatabase {name = "app", advisor = ADV}
`,
		"computed ignore list": `import forge

IGN = []
db = forge.ManagedDatabase {name = "app", advisor = forge.DatabaseAdvisor {ignore = IGN}}
`,
		"an element that is not a literal": `import forge

X = forge.DatabaseAdvisorIgnore {rule = "db-advise-bloat", relation = "e", reason = "r"}
db = forge.ManagedDatabase {name = "app", advisor = forge.DatabaseAdvisor {ignore = [X]}}
`,
		"an unpacked database": `import forge

BASE = {}
db = forge.ManagedDatabase {**BASE, name = "app"}
`,
		"a computed name": `import forge

N = "app"
db = forge.ManagedDatabase {name = N + ""}
`,
	} {
		t.Run(name, func(t *testing.T) {
			e := advisorIgnoreEdit{database: "app", entry: adviseIgnoreEntry}
			if got, _, err := e.apply(src); err == nil {
				t.Errorf("accepted:\n%s", got)
			}
		})
	}
}

// adviseIgnoreProject is a project whose two envs declare database app,
// with a report a run kept naming one finding.
func adviseIgnoreProject(t *testing.T) (dir, fp string) {
	t.Helper()
	dir = t.TempDir()
	for _, env := range []string{"dev", "prod"} {
		p := filepath.Join(dir, "deploy", "kcl", env, "main.k")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("import forge\n\ndb = forge.ManagedDatabase {\n    name = \"app\"\n}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fp = "3f9c0a1e2b4d"
	doc := dbAdviseDocument{Document: dbanalyze.NewDocument()}
	doc.Findings = []dbanalyze.Finding{{Rule: dbanalyze.RuleAdviseUnusedIndex, Severity: dbanalyze.SeverityWarning,
		FindingAdvice: &dbanalyze.FindingAdvice{Table: "orders", Index: "orders_created_at_idx", Fingerprint: fp}}}
	doc.Advise = dbanalyze.NewAdviseReport(nil, nil)
	doc.Advise.Database = "app"
	if err := saveAdviseReport(dir, "prod", "app", doc); err != nil {
		t.Fatal(err)
	}
	return dir, fp
}

// stubAdviseIgnoreRender stands in for the KCL runtime: each env's
// declaration of app carries the ignore entries its main.k spells.
func stubAdviseIgnoreRender(t *testing.T, reach bool) {
	t.Helper()
	prev := adviseIgnoreRender
	adviseIgnoreRender = func(_ context.Context, projectDir string) (map[string]*KCLEntities, error) {
		out := map[string]*KCLEntities{}
		for _, env := range []string{"dev", "prod"} {
			src, err := os.ReadFile(filepath.Join(projectDir, "deploy", "kcl", env, "main.k"))
			if err != nil {
				return nil, err
			}
			db := DatabaseEntity{Name: "app"}
			a, err := parseKCLForEdit(string(src))
			if err != nil {
				return nil, err
			}
			if lits := collectKCLFacts(a).schemas["DatabaseAdvisorIgnore"]; len(lits) > 0 && (reach || env == "dev") {
				db.Advisor = &DatabaseAdvisorEntity{Enabled: true}
				for _, l := range lits {
					v, _ := ignoreLiteralValues(l)
					db.Advisor.Ignore = append(db.Advisor.Ignore, DatabaseAdvisorIgnoreEntity{Rule: v.Rule, Relation: v.Relation, Reason: v.Reason, Until: v.Until})
				}
			}
			out[env] = &KCLEntities{Databases: []DatabaseEntity{db}}
		}
		return out, nil
	}
	t.Cleanup(func() { adviseIgnoreRender = prev })
}

func TestRunDBAdviseIgnoreByFingerprint(t *testing.T) {
	dir, fp := adviseIgnoreProject(t)
	stubAdviseIgnoreRender(t, true)
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	if err := runDBAdviseIgnore(context.Background(), &out, dir, fp, dbAdviseIgnoreOptions{reason: "the month-end report reads it", until: "2027-03-31"}, now); err != nil {
		t.Fatalf("ignore: %v", err)
	}
	for _, env := range []string{"dev", "prod"} {
		b, _ := os.ReadFile(filepath.Join(dir, "deploy", "kcl", env, "main.k"))
		if !strings.Contains(string(b), adviseIgnoreLiteral) {
			t.Errorf("%s/main.k lacks the entry:\n%s", env, b)
		}
	}
	if !strings.Contains(out.String(), "accepted db-advise-unused-index on orders_created_at_idx for database app until 2027-03-31") {
		t.Errorf("out:\n%s", out.String())
	}
	out.Reset()
	if err := runDBAdviseIgnore(context.Background(), &out, dir, fp, dbAdviseIgnoreOptions{reason: "the month-end report reads it", until: "2027-03-31"}, now); err != nil || !strings.Contains(out.String(), "nothing changed") {
		t.Errorf("again: %v %s", err, out.String())
	}
}

// An edit the render does not see in every env is undone.
func TestRunDBAdviseIgnoreRestoresAnEditAnEnvDoesNotSee(t *testing.T) {
	dir, _ := adviseIgnoreProject(t)
	stubAdviseIgnoreRender(t, false)
	before, _ := os.ReadFile(filepath.Join(dir, "deploy", "kcl", "prod", "main.k"))
	err := runDBAdviseIgnore(context.Background(), &bytes.Buffer{}, dir, "db-advise-bloat:events", dbAdviseIgnoreOptions{reason: "pruned nightly", database: "app"}, time.Now())
	if exitCodeForError(err) != exitWrong || !strings.Contains(err.Error(), "env prod") {
		t.Fatalf("err = %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "deploy", "kcl", "prod", "main.k"))
	if string(after) != string(before) {
		t.Errorf("not restored:\n%s", after)
	}
}

func TestRunDBAdviseIgnoreRefuses(t *testing.T) {
	dir, _ := adviseIgnoreProject(t)
	stubAdviseIgnoreRender(t, true)
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		arg string
		o   dbAdviseIgnoreOptions
	}{
		"no reason":           {"db-advise-bloat:events", dbAdviseIgnoreOptions{database: "app"}},
		"two-line reason":     {"db-advise-bloat:events", dbAdviseIgnoreOptions{database: "app", reason: "a\nb"}},
		"interpolation":       {"db-advise-bloat:events", dbAdviseIgnoreOptions{database: "app", reason: "${x}"}},
		"past until":          {"db-advise-bloat:events", dbAdviseIgnoreOptions{database: "app", reason: "r", until: "2026-01-01"}},
		"not a date":          {"db-advise-bloat:events", dbAdviseIgnoreOptions{database: "app", reason: "r", until: "soon"}},
		"unknown rule":        {"db-advise-nope:events", dbAdviseIgnoreOptions{database: "app", reason: "r"}},
		"not an advisor rule": {"blocking-index-build:events", dbAdviseIgnoreOptions{database: "app", reason: "r"}},
		"unknown fingerprint": {"ffffffffffff", dbAdviseIgnoreOptions{reason: "r"}},
		"undeclared database": {"db-advise-bloat:events", dbAdviseIgnoreOptions{database: "ledger", reason: "r"}},
	} {
		if err := runDBAdviseIgnore(context.Background(), &bytes.Buffer{}, dir, tc.arg, tc.o, now); exitCodeForError(err) != exitWrong {
			t.Errorf("%s: err = %v, want exit 1", name, err)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "deploy", "kcl", "dev", "main.k"))
	if strings.Contains(string(b), "DatabaseAdvisorIgnore") {
		t.Errorf("a refusal wrote:\n%s", b)
	}
}

// The kept report is the document --json prints, which ignore reads back.
func TestSaveAdviseReportRoundTrips(t *testing.T) {
	dir, fp := adviseIgnoreProject(t)
	b, err := os.ReadFile(filepath.Join(dir, ".forge", "db-advise", "prod", "app.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc adviseDoc
	if err := json.Unmarshal(b, &doc); err != nil || doc.Advise == nil || doc.Advise.Database != "app" || doc.Findings[0].Fingerprint != fp {
		t.Fatalf("kept report: %v %+v", err, doc)
	}
	if _, err := adviseReportPath(dir, "../x", "app"); err == nil {
		t.Error("an env that is not a file name was accepted")
	}
}
