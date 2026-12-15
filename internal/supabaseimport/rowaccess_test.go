package supabaseimport

import (
	"strings"
	"testing"
)

// fixtureCatalog is the shape a typical Supabase project's RLS takes, with
// each policy text exactly as postgres deparses it into pg_policies.
func fixtureCatalog() *Catalog {
	pol := func(table, name, cmd, using, check string, roles ...string) Policy {
		if len(roles) == 0 {
			roles = []string{"public"}
		}
		return Policy{Schema: "public", Table: table, Name: name, Permissive: true, Roles: roles, Command: cmd, Using: using, WithCheck: check}
	}
	return &Catalog{
		Tables: []Table{
			{Schema: "public", Name: "todos", RLS: true},
			{Schema: "public", Name: "projects", RLS: true, Comment: "Workspaces."},
			{Schema: "public", Name: "tasks", RLS: true},
			{Schema: "public", Name: "posts", RLS: true},
			{Schema: "public", Name: "announcements", RLS: true},
			{Schema: "public", Name: "audit_log", RLS: true},
			{Schema: "public", Name: "secrets", RLS: true},
			{Schema: "public", Name: "countries"},
			{Schema: "public", Name: "notes", RLS: true},
		},
		ForeignKeys: []ForeignKey{
			{Schema: "public", Table: "tasks", Name: "tasks_project_id_fkey", Columns: []string{"project_id"}, RefSchema: "public", RefTable: "projects", RefColumns: []string{"id"}},
		},
		Policies: []Policy{
			pol("todos", "view", "SELECT", "(( SELECT auth.uid() AS uid) = user_id)", ""),
			pol("todos", "insert", "INSERT", "", "(auth.uid() = user_id)"),
			pol("todos", "update", "UPDATE", "(auth.uid() = user_id)", ""),
			pol("todos", "delete", "DELETE", "(auth.uid() = user_id)", ""),
			pol("projects", "own", "ALL", "(owner_id = auth.uid())", "(owner_id = auth.uid())"),
			pol("tasks", "via project", "ALL", "(EXISTS ( SELECT 1\n   FROM projects p\n  WHERE ((p.id = tasks.project_id) AND (p.owner_id = auth.uid()))))", ""),
			pol("posts", "read published", "SELECT", "(published = true)", "", "anon", "authenticated"),
			pol("posts", "author writes", "INSERT", "", "(author_id = auth.uid())", "authenticated"),
			pol("posts", "author deletes", "DELETE", "(author_id = auth.uid())", "", "authenticated"),
			pol("announcements", "anyone reads", "SELECT", "true", ""),
			pol("audit_log", "admins", "SELECT", "((auth.jwt() ->> 'role'::text) = 'admin'::text)", ""),
			pol("notes", "owner reads", "SELECT", "(auth.uid() = user_id)", ""),
		},
	}
}

func TestTranslateRowAccess(t *testing.T) {
	cat := fixtureCatalog()
	got := map[string]TableAccess{}
	for _, ta := range TranslateRowAccess(cat) {
		got[ta.Table] = ta
	}
	cases := []struct {
		table  string
		access Access
		marker string
	}{
		{"public.todos", AccessOwner, "forge:owner=user_id"},
		{"public.projects", AccessOwner, "forge:owner=owner_id"},
		{"public.tasks", AccessOwner, "forge:owner=project_id>owner_id"},
		{"public.posts", AccessHandPort, ""},
		{"public.announcements", AccessPublicRead, "forge:public"},
		{"public.audit_log", AccessHandPort, ""},
		{"public.secrets", AccessDenyAll, "forge:unscoped"},
		{"public.countries", AccessNoRLS, ""},
		{"public.notes", AccessOwner, "forge:owner=user_id"},
	}
	for _, c := range cases {
		ta := got[c.table]
		if ta.Access != c.access {
			t.Errorf("%s: access %q, want %q (notes %v)", c.table, ta.Access, c.access, ta.Notes)
		}
		if c.marker == "" && ta.Marker != "" || c.marker != "" && !strings.HasPrefix(ta.Marker, c.marker) {
			t.Errorf("%s: marker %q, want prefix %q", c.table, ta.Marker, c.marker)
		}
	}
	// The owner-only-for-SELECT table says what clients could not do.
	if n := strings.Join(got["public.notes"].Notes, " "); !strings.Contains(n, "never INSERT/UPDATE/DELETE") {
		t.Errorf("notes: %q does not name the denied commands", n)
	}
	// The posts shape: owner on writes, a wider read — the hint names both.
	if n := strings.Join(got["public.posts"].Notes, " "); !strings.Contains(n, "author_id") || !strings.Contains(n, "published = true") {
		t.Errorf("posts hint %q does not name the owner column and the read predicate", n)
	}
}

func TestOwnerPathNeedsTheForeignKey(t *testing.T) {
	cat := fixtureCatalog()
	cat.ForeignKeys = nil // the same EXISTS, but no FK for forge:owner's `>` to follow
	for _, ta := range TranslateRowAccess(cat) {
		if ta.Table == "public.tasks" && ta.Access == AccessOwner {
			t.Fatalf("tasks translated to %q with no foreign key to hop through", ta.Marker)
		}
	}
}

func TestRestrictiveOrServiceRolePoliciesAreHandPorted(t *testing.T) {
	cat := fixtureCatalog()
	for i := range cat.Policies {
		if cat.Policies[i].Table == "projects" {
			cat.Policies[i].Roles = []string{"service_role"}
		}
		if cat.Policies[i].Table == "todos" && cat.Policies[i].Command == "DELETE" {
			cat.Policies[i].Permissive = false
		}
	}
	for _, ta := range TranslateRowAccess(cat) {
		if (ta.Table == "public.projects" || ta.Table == "public.todos") && ta.Access != AccessHandPort {
			t.Errorf("%s: %s, want hand-port", ta.Table, ta.Access)
		}
	}
}

func TestRowAccessMigrationKeepsAnExistingComment(t *testing.T) {
	cat := fixtureCatalog()
	sql := RowAccessMigration(TranslateRowAccess(cat), cat)
	for _, want := range []string{
		`COMMENT ON TABLE "public"."projects" IS 'Workspaces. forge:owner=owner_id';`,
		`COMMENT ON TABLE "public"."tasks" IS 'forge:owner=project_id>owner_id';`,
		`COMMENT ON TABLE "public"."announcements" IS 'forge:public: `,
		`COMMENT ON TABLE "public"."secrets" IS 'forge:unscoped: `,
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("row access migration lacks %q:\n%s", want, sql)
		}
	}
	if strings.Contains(sql, "posts") || strings.Contains(sql, "countries") {
		t.Errorf("a hand-port or no-RLS table got a marker:\n%s", sql)
	}
}

func TestNormalizeExpr(t *testing.T) {
	for in, want := range map[string]string{
		"(( SELECT auth.uid() AS uid) = user_id)": "auth.uid() = user_id",
		"((auth.uid())::text = (user_id)::text)":  "auth.uid() = user_id",
		"(a) AND (b)":                             "a AND b",
		"true":                                    "true",
	} {
		if got := normalizeExpr(in); got != want {
			t.Errorf("normalizeExpr(%q) = %q, want %q", in, got, want)
		}
	}
}
