---
name: advise
description: The query & schema advisor — what it judges (foreign keys no index serves, duplicate, invalid and unused indexes, large tables read in full, slow statements from pg_stat_statements, bloat), declaring it per database in KCL (forge.DatabaseAdvisor thresholds, rule severities, accepted findings; forge.DatabaseAdvisorSampling per env), installing pg_stat_statements and hypopg on a ManagedDatabase (spec.extensions), trying an index before building it (ExplainHypothetical), the pkg/dbanalyze Advise library, and what is not built yet (the advise command, the Reliant Cloud sampler, the Advisor tab).
---

# The query & schema advisor

`forge db analyze` judges a change before it merges. The advisor judges the
database as it is: its catalog (which indexes exist, which foreign keys they
serve) and how it has been used (which indexes are read, which tables are
scanned in full, which statements are slow). Both share one rule engine,
`pkg/dbanalyze`, and one finding shape.

## What is built, and what is not yet

Be exact with users about this; a declared field that nothing reads yet does
nothing yet.

| Piece | State |
|---|---|
| The rules (`dbanalyze.Advise`) and the snapshot they read (`StatsSnapshot`) | **built**, a Go library |
| Trying an index first (`ExplainHypothetical`, hypopg or a rolled-back build) | **built**, a Go library |
| `forge.DatabaseAdvisor` table sizes (`large_table_rows`, `small_table_rows`, `table_rows`) | **read** by `forge db analyze` |
| The rest of `forge.DatabaseAdvisor` (rule severities, `ignore`, the runtime thresholds) | **declared only**: read by the advise command and the sampler once they ship |
| `forge.DatabaseAdvisorSampling` (per env) | **declared only**: no sampler reads a database yet |
| `spec.extensions.pgStatStatements` on a ManagedDatabase | **rendered** on a cluster you run; on Reliant Cloud, refused until the control plane advertises `tracks-database-statements` |
| `spec.extensions.hypopg` on a ManagedDatabase | **refused** on a cluster you run (the image lacks it); on Reliant Cloud, refused until the control plane advertises `installs-database-hypopg` |
| an advise command under forge db (per env, with a fix that writes a CONCURRENTLY migration, and an ignore that writes KCL) | **not built** |
| The Database → Advisor tab, advisor issues | **not built** |

Until the command ships, a project reads the advisor from Go:

```go
src, _ := dbanalyze.OpenSource(ctx, dsn) // read-only; a pg_monitor role reads every counter
base, _ := src.StatsSnapshot(ctx)        // keep it: the runtime rules diff two snapshots
// … a day, a week later …
cur, _ := src.StatsSnapshot(ctx)
findings := dbanalyze.Advise(cur, dbanalyze.AdviseOptions{Baseline: base})
```

A snapshot is plain JSON (`forge.db-stats/v1`): store it, diff it later.

## The rules

| Rule | Needs | Fires when |
|---|---|---|
| `db-advise-fk-without-index` | the catalog | a foreign key no valid, full btree (or one-column hash) index leads with |
| `db-advise-duplicate-index` | the catalog | an index another makes redundant: the same definition, or a btree prefix |
| `db-advise-invalid-index` | the catalog | an index a failed `CREATE INDEX CONCURRENTLY` left invalid |
| `db-advise-unused-index` | two snapshots ≥ `unused_window_days` apart | no scan read it; never a unique, primary, constraint or partitioned index, nor a foreign key's only index |
| `db-advise-large-seqscan` | two snapshots ≥ 1h apart | a table of ≥ `large_table_rows` read in full at least once an hour |
| `db-advise-slow-query` | pg_stat_statements | a statement's mean execution time reaches `slow_query_mean_ms` |
| `db-advise-bloat` | one snapshot | dead rows are ≥ `bloat_ratio` of a table's rows |

Every finding carries `table`, `index`, `columns`, `evidence`, a
`fingerprint` that names it across snapshots (never the database's name:
scope it yourself), and `suggested_sql`: each element one statement that must
be the only statement of its migration file (`CREATE`/`DROP INDEX
CONCURRENTLY` cannot run in a transaction).

**Counters are per server.** A replica counts its own scans: an index only
replicas read looks unused on the primary. Sum the replicas' snapshots before
judging unused indexes. A stats reset (`pg_stat_reset`, a failover) restarts
the window: Advise starts it at the reset.

## Declaring it (KCL)

The advisor is a fact of the database, like its migration safety: declare it
the same in every env. Sampling is per env.

```kcl
forge.ManagedDatabase {
    name = "default"
    migrations = forge.DatabaseMigrations {}
    advisor = forge.DatabaseAdvisor {
        large_table_rows = 5000000        # default 1000000
        small_table_rows = 10000          # smaller tables get no scan/index finding
        table_rows = {"orders": 40000000} # sizes for a database that cannot size a table (scratch)
        slow_query_mean_ms = 250          # default 100
        unused_window_days = 30           # default 14
        bloat_ratio = 0.4                 # default 0.3
        rules = {"db-advise-duplicate-index": "error", "db-advise-bloat": "off"}  # error|warn|info|off
        ignore = [forge.DatabaseAdvisorIgnore {
            rule = "db-advise-unused-index"      # or "*"
            relation = "orders_created_at_idx"   # the table or index; "schema.name" outside public
            reason = "the month-end report reads it"
            until = "2027-03-31"                 # optional; reported again after it
        }]
    }
    advisor_sampling = forge.DatabaseAdvisorSampling {enabled = True, interval = "1h"}  # this env only
    spec = {extensions = {pgStatStatements = True}}
}
```

An `ExternalDatabase` that samples names a pg_monitor role:
`advisor_sampling = forge.DatabaseAdvisorSampling {enabled = True,
monitor_role_secret = "ledger-monitor"}` (Secret key `password`). Never the
query role: pg_monitor reads statistics, not rows.

forge.yaml's `database.analyze.large_table_rows`, `small_table_rows` and
`table_rows` are deprecated for these: still read while no advisor is
declared, ignored once one is, and `forge lint --migration-safety` warns
(`database-analyze-sizes-deprecated`). `database.analyze.target` stays where
it is: it says where `forge db analyze` runs.

## pg_stat_statements and hypopg

`spec.extensions.pgStatStatements = True` renders a `pg_stat_statements.*`
parameter on the CloudNativePG Cluster, and CloudNativePG preloads the library
and creates the extension in every database. **Adding it to a running
database restarts its instances once** (one at a time with `instances >= 2`):
schedule it. Without it a snapshot says why in `statements_note`, and the
slow-query rule has nothing to read.

`hypopg` lets a session plan with an index that does not exist, in backend
memory only: safe on production. `ExplainHypothetical` uses it when the
database has it, and returns `ErrNoHypopg` on a read-only `Source` when it
does not; on a clone or scratch database (`Session`) it builds the index in
a transaction it rolls back instead, which is exact but takes the build's
time and lock, so never on production.

```go
plan, err := src.ExplainHypothetical(ctx, "SELECT * FROM orders WHERE customer_id = $1",
    finding.SuggestedSQL)
plan.Improves() // cheaper, and the plan reads one of the indexes
```

## Related

- `db/analyze`: the pre-merge half (migrations, captured queries).
- `db/query`: reading an env's data, the read-only role.
