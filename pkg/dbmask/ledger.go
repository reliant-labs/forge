package dbmask

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/jackc/pgx/v5"
)

// migrationLedgerTables are the migrators' own bookkeeping tables:
// golang-migrate's schema_migrations, and migratekit's
// schema_migrations_compat and schema_migrations_applied beside it. Inspect
// (through forge/pkg/schemadef) leaves them out of every plan; a copy with
// Options.MigrationLedger copies them verbatim instead.
var migrationLedgerTables = []string{"schema_migrations", "schema_migrations_compat", "schema_migrations_applied"}

// ledgerTable is one migration ledger table of the source and the columns it
// is copied by, in the source's order.
type ledgerTable struct {
	Schema, Name string
	Columns      []string
}

func (t ledgerTable) ident() string { return pgx.Identifier{t.Schema, t.Name}.Sanitize() }

func (t ledgerTable) qualified() string { return t.Schema + "." + t.Name }

// sourceLedger lists the migration ledger tables the source holds, in every
// user schema, with their stored (non-generated) columns.
func sourceLedger(ctx context.Context, source *pgx.Conn) ([]ledgerTable, error) {
	rows, err := source.Query(ctx, `
		SELECT c.table_schema, c.table_name, c.column_name
		FROM information_schema.columns c
		JOIN information_schema.tables t
		  ON t.table_schema = c.table_schema AND t.table_name = c.table_name
		WHERE t.table_type = 'BASE TABLE'
		  AND c.table_name = ANY($1)
		  AND c.table_schema NOT IN ('pg_catalog', 'information_schema')
		  AND c.is_generated = 'NEVER'
		ORDER BY c.table_schema, c.table_name, c.ordinal_position`, migrationLedgerTables)
	if err != nil {
		return nil, fmt.Errorf("dbmask: list the source's migration ledger: %w", err)
	}
	defer rows.Close()
	var out []ledgerTable
	for rows.Next() {
		var schema, table, column string
		if err := rows.Scan(&schema, &table, &column); err != nil {
			return nil, fmt.Errorf("dbmask: list the source's migration ledger: %w", err)
		}
		if n := len(out); n == 0 || out[n-1].Schema != schema || out[n-1].Name != table {
			out = append(out, ledgerTable{Schema: schema, Name: table})
		}
		out[len(out)-1].Columns = append(out[len(out)-1].Columns, column)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("dbmask: list the source's migration ledger: %w", err)
	}
	return out, nil
}

// checkLedgerTarget refuses a target that lacks a ledger table or column the
// source has, or whose ledger table already holds rows: the target's ledger
// is written only by the copy, like every table it loads.
func checkLedgerTarget(ctx context.Context, target *pgx.Conn, ledger []ledgerTable) error {
	for _, t := range ledger {
		rows, err := target.Query(ctx, `
			SELECT column_name FROM information_schema.columns
			WHERE table_schema = $1 AND table_name = $2`, t.Schema, t.Name)
		if err != nil {
			return fmt.Errorf("dbmask: read the target's columns of the migration ledger %s: %w", t.qualified(), err)
		}
		have, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("dbmask: read the target's columns of the migration ledger %s: %w", t.qualified(), err)
		}
		if len(have) == 0 {
			return fmt.Errorf("dbmask: the target has no migration ledger table %s — build the target from the source's schema (pg_dump --schema-only) first", t.qualified())
		}
		for _, c := range t.Columns {
			if !contains(have, c) {
				return fmt.Errorf("dbmask: the target's migration ledger %s has no column %s — build the target from the source's schema first", t.qualified(), c)
			}
		}
		var nonEmpty bool
		if err := target.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM "+t.ident()+")").Scan(&nonEmpty); err != nil {
			return fmt.Errorf("dbmask: check the target's migration ledger %s is empty: %w", t.qualified(), err)
		}
		if nonEmpty {
			return fmt.Errorf("%w: the migration ledger %s — a copy with the ledger needs a target whose schema was built without running the migrator (pg_dump --schema-only), which would have filled it",
				ErrTargetNotEmpty, t.qualified())
		}
	}
	return nil
}

// copyLedgerTable streams one ledger table verbatim from the source's
// snapshot into the target's load transaction.
func copyLedgerTable(ctx context.Context, source, target *pgx.Conn, t ledgerTable) (int64, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	cols := make([]string, len(t.Columns))
	for i, c := range t.Columns {
		cols[i] = pgx.Identifier{c}.Sanitize()
	}
	list := strings.Join(cols, ", ")

	r, w := io.Pipe()
	srcDone := make(chan error, 1)
	go func() {
		_, err := source.PgConn().CopyTo(ctx, w, "COPY "+t.ident()+" ("+list+") TO STDOUT")
		_ = w.CloseWithError(err)
		srcDone <- err
	}()
	tag, copyErr := target.PgConn().CopyFrom(ctx, r, "COPY "+t.ident()+" ("+list+") FROM STDIN")
	_ = r.CloseWithError(io.ErrClosedPipe)
	cancel()
	srcErr := <-srcDone
	switch {
	case srcErr != nil && !errors.Is(srcErr, io.ErrClosedPipe) && !errors.Is(srcErr, context.Canceled):
		return 0, fmt.Errorf("read the source: %w", srcErr)
	case copyErr != nil:
		return 0, fmt.Errorf("write the target: %w", copyErr)
	}
	return tag.RowsAffected(), nil
}
