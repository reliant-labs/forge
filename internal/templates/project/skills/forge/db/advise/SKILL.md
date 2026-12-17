---
name: advise
description: The query & schema advisor — `forge db advise <env> --live` (foreign keys no index serves, duplicate, invalid and unused indexes, large tables read in full, slow statements from pg_stat_statements, bloat), --save/--baseline snapshots, --json, exit codes, --fix writing each index change as its own migration, `forge db advise ignore` writing an accepted finding into KCL; declaring it per database (forge.DatabaseAdvisor thresholds, rule severities, accepted findings; forge.DatabaseAdvisorSampling per env), pg_stat_statements and hypopg on a ManagedDatabase (spec.extensions), trying an index first (ExplainHypothetical), and what is not built yet (the Reliant Cloud sampler and stored report, the Advisor tab).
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
| `forge db advise <env> --live`: a snapshot taken now, the rules, `--json`, `--fix`, `--save` / `--baseline` | **built** |
| The rest of `forge.DatabaseAdvisor` (rule severities, `ignore`, the runtime thresholds) | **read** by `forge db advise` |
| `forge db advise ignore` (writes an ignore entry into the database's KCL) | **built** |
| `forge db advise <env>` without `--live`: the report Reliant Cloud's sampler stores | **not built**: refuses, exit 2 |
| `forge.DatabaseAdvisorSampling` (per env) | **declared only**: no sampler reads a database yet |
| `spec.extensions.pgStatStatements` on a ManagedDatabase | **rendered** on a cluster you run; on Reliant Cloud, refused until the control plane advertises `tracks-database-statements` |
| `spec.extensions.hypopg` on a ManagedDatabase | **refused** on a cluster you run (the image lacks it); on Reliant Cloud, refused until the control plane advertises `installs-database-hypopg` |
| The Database → Advisor tab, advisor issues | **not built** |

## Running it

```bash
forge db advise dev --live                          # a snapshot now; findings as a table
forge db advise dev --live --save "$HOME/advise/dev-base.json"
forge db advise dev --live --baseline "$HOME/advise/dev-base.json" --json   # a week later: unused indexes, full scans
forge db advise dev --live --fix                    # write a migration per suggested statement
forge db advise prod --live --database ledger --confirm-env prod --reason "ISS-7f3a"
```

`--live` reads the database through the route `forge db query` uses (`db/query`):
the workload's `DATABASE_URL` (`--workload`, default `api`), a port-forward to a
cluster or external database (`--database`), or your own route (`--addr`). It
reads as the same read-only role, under the env's `data_access` policy (an
audited env needs `--confirm-env <env>` and `--reason`), and appends the read
to `.forge/audit/<env>.jsonl`. It reads only the catalog and the statistics
views, in a read-only transaction with a statement timeout (`--timeout`,
default 30s): never a table's rows. A hosted env's database is refused (exit 2):
the control plane reads it, and its advisor sampler is not built. Without
`--live` the command means that sampler's stored report, and refuses (exit 2)
until it exists.

A role that is not granted `pg_monitor` sees other roles' statement text as
`<insufficient privilege>`; the slow-query findings then name a `queryid`.

**The window.** unused-index and large-seqscan compare counters over time.
`--save <file>` keeps the snapshot (owner-readable JSON, `forge.db-stats/v1`);
a later `--baseline <file>` judges the change since it. Without one the window
starts at the counters' last reset when the server knows it; otherwise the two
rules report nothing, and the report says so under `summary.skipped`.

**Grading.** Each finding's severity is the rule's own (warning, or info), then
`lint.rules` and the warn-first rollout as `forge lint` grades its rules, then
the database's `forge.DatabaseAdvisor.rules`, which wins. A rule set `off` is
dropped. An `ignore` entry moves its finding to `advise.accepted`. `--rule <id>`
narrows the report; `--fail-on error|warning|info` (default `error`) picks what
fails the run.

**Exit codes.** 0: no finding at or above `--fail-on`. 1: a finding at or above
it, or the request is wrong (a flag, the data_access policy, a `--fix` the
migration-safety lint refuses). 2: forge could not look (no stored report, a
hosted env, the database unreachable, the snapshot failed). A finding never
reads as 2, and "could not look" never as 0.

**`--json`** prints `forge.db-analyze/v1` with `summary.kind = "advise"`:
`ok`, `exit_code`, `error`, `target` (`kind: live`, `identity` host:port/db,
server version), `findings`, `summary` (`kind`, `skipped`), `scope` (env,
transport, workload, database, policy), `fixes` (with `--fix`) and `advise`:
`database`, `taken_at`, `stats_reset`, `baseline_taken_at`, `baseline_ignored`,
`window_start`, the counts `tables` / `indexes` / `statements`,
`statements_note`, and `accepted` (each finding with `accepted_by`: `rule`,
`relation`, `reason`, `until`). Every run keeps this document in
`.forge/db-advise/<env>/<database>.json` (gitignored), which is where `ignore`
finds a fingerprint.

## Fixing a finding: --fix

`--fix` writes every reported finding's `suggested_sql`, one statement per
migration file, into the database's migrations directory, named
`<version>_advise_<create|drop>_<index>.up.sql`; `--finding <fingerprint>`
(repeatable) writes only those, and refuses one with no suggested SQL (a slow
query, a duplicate that backs a constraint) or one the run did not report. Each
file:

- holds its statement alone: `CREATE` / `DROP INDEX CONCURRENTLY` cannot run in
  a transaction, and forge's migrator runs a lone statement outside one;
- declares `-- forge:backward-compatible — …` (an index changes how fast the
  previous release's queries run, not what they return);
- marks a drop `-- forge:allow-destructive — <rule>, finding <fingerprint>`, so
  `forge project audit` lists it with the deliberate drops.

The files are then linted with the database's migration-safety rules: an error
in any of them removes every file the run wrote and fails it (exit 1). A
database whose migrations another tool applies (goose, atlas, …) is refused:
write those by hand. A finding with two statements (an invalid index: drop,
then rebuild) gets two files, in that order. Review, then
`forge db migrate up` applies them as any other migration.

## Accepting a finding: ignore

```bash
forge db advise ignore 3f9c0a1e2b4d --reason "the month-end report reads it"
forge db advise ignore db-advise-bloat:events --reason "pruned nightly" --until 2027-03-31 --database ledger
```

Name the finding by the fingerprint a run printed, or as `<rule>:<relation>`
(the table or index). The command writes a `forge.DatabaseAdvisorIgnore` into
every literal declaration of the database under `deploy/kcl` (a database's
advisor is declared the same in every env), renders every env, and restores
the files unless each env declaring the database carries it. It refuses, and
prints the lines to add by hand, when the advisor or its `ignore` list is
computed rather than a literal. From then on the finding is listed under
`advise.accepted` and gates nothing; past `--until` it is reported again.

## From Go

The command is `pkg/dbanalyze` with a route and a grading around it; a program
reads the advisor the same way:

```go
src, _ := dbanalyze.OpenSource(ctx, dsn) // read-only; a pg_monitor role reads every counter
base, _ := src.StatsSnapshot(ctx)        // keep it: the runtime rules diff two snapshots
// … a day, a week later …
cur, _ := src.StatsSnapshot(ctx)
findings := dbanalyze.Advise(cur, dbanalyze.AdviseOptions{Baseline: base})
```

A snapshot is plain JSON (`forge.db-stats/v1`): store it, diff it later.
`dbanalyze.NewSource` wraps a connection you opened yourself (a tunnel, a
role of your choosing), and `dbanalyze.NewAdviseReport` fills a document's
`advise` block.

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
