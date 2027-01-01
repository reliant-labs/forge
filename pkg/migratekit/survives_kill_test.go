package migratekit

import "testing"

// SurvivesKill is the migrator's own decision, for each way a file can run.
func TestSurvivesKill(t *testing.T) {
	for _, c := range []struct {
		sql  string
		want bool
	}{
		{"ALTER TABLE a ADD COLUMN b INT; UPDATE a SET b = 1;", true},
		{"CREATE INDEX CONCURRENTLY IF NOT EXISTS a_id ON a (id);", true},
		{"DROP INDEX CONCURRENTLY IF EXISTS a_id;", true},
		{"CREATE INDEX CONCURRENTLY a_id ON a (id);", false},
		{"DROP INDEX CONCURRENTLY a_id;", false},
		{"DO $$ BEGIN END $$;", false},
		{"BEGIN; ALTER TABLE a ADD COLUMN b INT; COMMIT;", false},
		{"SELECT 1; DELETE FROM schema_migrations;", false},
		{"-- nothing to do", false},
	} {
		if got := SurvivesKill([]byte(c.sql)); got != c.want {
			t.Errorf("SurvivesKill(%q) = %t, want %t", c.sql, got, c.want)
		}
		g := &lockGuard{versionTable: "schema_migrations", atomic: true}
		body := []byte(c.sql)
		if runs := g.commitsWithItsVersion(body) || planFile(body).index != nil; runs != c.want {
			t.Errorf("the migrator treats %q as surviving = %t, want %t", c.sql, runs, c.want)
		}
	}
}
