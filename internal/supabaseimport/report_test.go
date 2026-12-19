package supabaseimport

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReportListsWhatIsLeftAndNoSecrets(t *testing.T) {
	cat := fixtureCatalog()
	r := &Report{
		Schema: ReportSchema, Mode: ModeWrite,
		Source:    Source{Host: "db.example:5432/postgres", ServerMajor: 17, Schemas: []string{"public"}},
		RowAccess: TranslateRowAccess(cat),
		Users: MapUsers([]AuthUser{
			{ID: "a", Email: strp("a@example.test"), EncryptedPassword: strp(testBcrypt)},
			{ID: "p", Phone: strp("1555")},
		}, nil),
		UsersTotal: 2,
		Buckets:    PlanBuckets([]Bucket{{ID: "Docs", FileSizeLimit: new(int64)}}, nil),
		CronJobs:   []CronJob{{Name: "nightly", Schedule: "0 3 * * *", Command: "delete from t"}},
		Functions:  []Function{{Name: "mailer", UsesSupabase: true}}, FunctionsMode: "keep",
		Changes: []Change{
			{Kind: ChangePolicy, Object: "public.todos"}, {Kind: ChangePolicy, Object: "public.todos"},
			{Kind: ChangeManagedRef, Object: "public.mine", Detail: "CREATE VIEW public.mine AS"},
		},
		ExtensionsLeft: map[string]string{"pg_graphql": "Supabase's", "postgis": "not stock"},
	}
	r.CompileLeft()
	areas := map[string]int{}
	for _, l := range r.Left {
		areas[l.Area]++
	}
	want := map[string]int{"row access": 3, "auth": 1, "storage": 1, "jobs": 1, "functions": 1, "schema": 2}
	for a, n := range want {
		if areas[a] != n {
			t.Errorf("%d %q items left, want %d: %+v", areas[a], a, n, r.Left)
		}
	}
	md := r.Markdown()
	for _, s := range []string{"## Left to do (9)", "`public.todos` ×2", "forge:owner=project_id>owner_id", "pg_cron nightly", "private-docs"} {
		if !strings.Contains(md, s) && !strings.Contains(md, strings.ReplaceAll(s, "private-docs", "docs")) {
			t.Errorf("report lacks %q:\n%s", s, md)
		}
	}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range []string{md, string(raw)} {
		if strings.Contains(doc, testBcrypt) {
			t.Fatal("the report carries a password hash")
		}
	}
}
