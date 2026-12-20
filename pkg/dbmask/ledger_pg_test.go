package dbmask

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
)

// ledgerDDL is the migrators' bookkeeping as golang-migrate and migratekit
// create it, plus a second schema's ledger: what pg_dump --schema-only
// carries into a target, without the rows.
const ledgerDDL = `
CREATE TABLE schema_migrations (version BIGINT PRIMARY KEY, dirty BOOLEAN NOT NULL);
CREATE TABLE schema_migrations_applied (
    version BIGINT PRIMARY KEY,
    name TEXT NOT NULL,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE SCHEMA billing;
CREATE TABLE billing.schema_migrations (version BIGINT PRIMARY KEY, dirty BOOLEAN NOT NULL);
`

const ledgerRows = `
INSERT INTO schema_migrations VALUES (20261201000003, false);
INSERT INTO schema_migrations_applied (version, name, applied_at) VALUES
  (20261201000001, 'users', '2026-12-01 10:00:00+00'),
  (20261201000002, 'orders', '2026-12-01 10:00:01+00'),
  (20261201000003, 'audit_logs', '2026-12-01 10:00:02+00');
INSERT INTO billing.schema_migrations VALUES (7, false);
`

const ledgerDump = `
SELECT 'public:' || version || ':' || dirty FROM schema_migrations
UNION ALL SELECT 'applied:' || version || ':' || name || ':' || applied_at FROM schema_migrations_applied
UNION ALL SELECT 'billing:' || version || ':' || dirty FROM billing.schema_migrations
ORDER BY 1`

// ledgerPair is newPair with the ledger's tables on both sides and its rows
// in the source; extraTarget runs on the target after them.
func ledgerPair(t *testing.T, extraTarget string) pgPair {
	t.Helper()
	p := newPair(t)
	ctx := context.Background()
	for _, stmt := range []struct {
		target bool
		sql    string
	}{{false, ledgerDDL}, {false, ledgerRows}, {true, ledgerDDL}, {true, extraTarget}} {
		conn := p.source
		if stmt.target {
			conn = p.target
		}
		if stmt.sql == "" {
			continue
		}
		if _, err := conn.Exec(ctx, stmt.sql); err != nil {
			t.Fatalf("setup: %v", err)
		}
	}
	return p
}

// With MigrationLedger, a copy carries the ledger verbatim, so a migrator
// run against it applies only the migrations it lacks; without it, the
// ledger stays empty, as before the option existed.
func TestCopy_MigrationLedger(t *testing.T) {
	requireRealPG(t)
	ctx := context.Background()

	p := ledgerPair(t, "")
	res, err := Copy(ctx, p.source, p.target, p.plan(t, Policy{}), Options{MigrationLedger: true})
	if err != nil {
		t.Fatalf("Copy: %v", err)
	}
	want := queryStrings(t, p.source, ledgerDump)
	if got := queryStrings(t, p.target, ledgerDump); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the target's ledger:\n%s\nwant the source's:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	var ledger []string
	for _, l := range res.Ledger {
		ledger = append(ledger, l.Schema+"."+l.Table+"="+strconv.FormatInt(l.Rows, 10))
	}
	if got := strings.Join(ledger, ","); got != "billing.schema_migrations=1,public.schema_migrations=1,public.schema_migrations_applied=3" {
		t.Errorf("Result.Ledger = %s", got)
	}
	if res.Rows() != 8 {
		t.Errorf("Rows() = %d, want the plan's 8 rows, the ledger not counted", res.Rows())
	}
	// The ledger is never part of a plan, so it is never masked.
	for _, tp := range p.plan(t, Policy{}).Tables {
		if strings.HasPrefix(tp.Name, "schema_migrations") {
			t.Errorf("the plan includes the ledger table %s", tp.qualified())
		}
	}

	off := ledgerPair(t, "")
	res, err = Copy(ctx, off.source, off.target, off.plan(t, Policy{}), Options{})
	if err != nil {
		t.Fatalf("Copy without the ledger: %v", err)
	}
	if got := queryStrings(t, off.target, ledgerDump); len(got) != 0 || res.Ledger != nil {
		t.Errorf("a copy without MigrationLedger wrote the ledger: %v %+v", got, res.Ledger)
	}
}

// The ledger is checked before anything loads and copied in the load's one
// transaction: a target whose ledger is missing or already holds rows copies
// nothing, and a ledger that fails to load rolls the masked rows back too.
func TestCopy_MigrationLedgerRefusals(t *testing.T) {
	requireRealPG(t)
	ctx := context.Background()
	for name, tc := range map[string]struct {
		target   string
		wantErr  string
		notEmpty bool
	}{
		"ledger already holds rows": {
			target: "INSERT INTO schema_migrations VALUES (20261201000003, false);", notEmpty: true,
			wantErr: "the migration ledger public.schema_migrations",
		},
		"ledger table missing": {
			target:  "DROP TABLE billing.schema_migrations;",
			wantErr: "the target has no migration ledger table billing.schema_migrations",
		},
		"ledger column missing": {
			target:  "ALTER TABLE schema_migrations_applied DROP COLUMN name;",
			wantErr: "public.schema_migrations_applied has no column name",
		},
		"ledger fails to load": {
			target:  "ALTER TABLE billing.schema_migrations ADD CONSTRAINT small CHECK (version < 5);",
			wantErr: "copy the migration ledger billing.schema_migrations",
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := ledgerPair(t, tc.target)
			_, err := Copy(ctx, p.source, p.target, p.plan(t, Policy{}), Options{MigrationLedger: true})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want it to name %q", err, tc.wantErr)
			}
			if got := errors.Is(err, ErrTargetNotEmpty); got != tc.notEmpty {
				t.Errorf("errors.Is(err, ErrTargetNotEmpty) = %v, want %v", got, tc.notEmpty)
			}
			if got := queryStrings(t, p.target, "SELECT count(*)::text FROM users"); got[0] != "0" {
				t.Errorf("the target holds %s users after a refused copy, want none", got[0])
			}
		})
	}
}
