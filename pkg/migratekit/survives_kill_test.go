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
		{"DO $$ BEGIN UPDATE a SET b = 1; END $$;", true},
		{"ALTER TABLE a ADD COLUMN b INT; DO $x$ BEGIN PERFORM 1; END $x$ LANGUAGE plpgsql;", true},
		{"DO LANGUAGE plpgsql $$ BEGIN RAISE EXCEPTION 'no'; END $$;", true},
		{"DO $$ BEGIN INSERT INTO a VALUES (1) ON CONFLICT DO NOTHING; END $$;", true},
		{"DO $$ BEGIN /* COMMIT; */ UPDATE a SET b = 'COMMIT'; END $$;", true},
		{"DO $$ BEGIN UPDATE a SET b = 1; COMMIT; END $$;", false},
		{"DO $$ BEGIN UPDATE a SET b = 1; ROLLBACK; END $$;", false},
		{"DO $$ BEGIN CALL p(); END $$;", false},
		{"DO $$ BEGIN EXECUTE 'COMMIT'; END $$;", false},
		{"DO $$ BEGIN DO $x$ BEGIN COMMIT; END $x$; END $$;", false},
		{"DO $$ BEGIN DO LANGUAGE plpgsql $x$ BEGIN COMMIT; END $x$; END $$;", false},
		{"DO $$ BEGIN UPDATE a SET b = 1; EXCEPTION WHEN others THEN NULL; END $$;", false},
		{"DO 'BEGIN COMMIT; END';", false},
		{"DO LANGUAGE plpython3u $$ plpy.commit() $$;", false},
		{"DO $$ BEGIN UPDATE a SET b = 1; END", false},
		{"DO $$ BEGIN DELETE FROM schema_migrations; END $$;", false},
		{"DO $$ BEGIN PERFORM 1; END $$; VACUUM a;", false},
		{"DO $$ BEGIN PERFORM 1; END $$; CREATE INDEX CONCURRENTLY i ON a (b);", false},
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
