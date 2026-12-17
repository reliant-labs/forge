"""
Positive test — a database declares its query & schema advisor, and an env
its advisor sampling.

Pins:
  1. `advisor` renders on a managed, an external and a schema-only database,
     with its defaults spelled, whether or not the database declares
     migrations.
  2. `advisor_sampling` renders on a managed and an external database; an
     external one carries its monitor_role_secret.
  3. A database that declares neither renders exactly as before.
  4. spec.extensions renders on the database's spec, only when declared.
"""

import forge

_bundle = forge.Bundle {
    project = "shop"
    env = "prod"
    cluster_target = forge.ClusterTarget {cluster = "c", namespace = "shop-prod"}
    databases = [
        forge.ManagedDatabase {
            name = "default"
            migrations = forge.DatabaseMigrations {}
            advisor = forge.DatabaseAdvisor {
                slow_query_mean_ms = 250
                table_rows = {"orders": 5000000}
                rules = {"db-advise-unused-index": "off", "db-advise-bloat": "info"}
                ignore = [
                    forge.DatabaseAdvisorIgnore {rule = "db-advise-fk-without-index", relation = "audit_log", reason = "append-only"}
                    forge.DatabaseAdvisorIgnore {rule = "*", relation = "legacy.events", reason = "being retired", until = "2027-03-31"}
                ]
            }
            advisor_sampling = forge.DatabaseAdvisorSampling {enabled = True, interval = "1h"}
        }
        forge.ManagedDatabase {name = "cache"}
        forge.ManagedDatabase {name = "runtime-only", advisor = forge.DatabaseAdvisor {}}
        forge.ManagedDatabase {name = "stats", spec = {extensions = {pgStatStatements = True}}}
    ]
    external_databases = [forge.ExternalDatabase {
        name = "ledger"
        service = "pgbouncer"
        database = "ledger"
        username = "ledger_ro"
        password_secret = "ledger-ro"
        advisor_sampling = forge.DatabaseAdvisorSampling {enabled = True, monitor_role_secret = "ledger-monitor"}
    }]
    schema_only_databases = [forge.Database {
        name = "analytics"
        migrations = forge.DatabaseMigrations {dir = "analytics/migrations"}
        advisor = forge.DatabaseAdvisor {enabled = False}
    }]
}

_out = forge.render(_bundle)
_dbs = {d.name: d for d in _out.databases}
_ext = {x.name: x for x in _out.external_databases}
_only = {d.name: d for d in _out.schema_only_databases}

assert_default_advisor = _dbs["default"].advisor == {
    "enabled": True, "large_table_rows": 1000000, "small_table_rows": 10000, "table_rows": {"orders": 5000000},
    "slow_query_mean_ms": 250, "unused_window_days": 14, "bloat_ratio": 0.3,
    "rules": {"db-advise-unused-index": "off", "db-advise-bloat": "info"},
    "ignore": [
        {"rule": "db-advise-fk-without-index", "relation": "audit_log", "reason": "append-only"}
        {"rule": "*", "relation": "legacy.events", "reason": "being retired", "until": "2027-03-31"}
    ]
}
assert_default_sampling = _dbs["default"].advisor_sampling == {"enabled": True, "interval": "1h"}
assert_runtime_only = _dbs["runtime-only"].advisor.enabled and "migrations" not in _dbs["runtime-only"]
assert_cache_unchanged = "advisor" not in _dbs["cache"] and "advisor_sampling" not in _dbs["cache"]
assert_stats_extensions = _dbs["stats"].spec.extensions == {"pgStatStatements": True}
assert_cache_no_extensions = "extensions" not in _dbs["cache"].spec
assert_ledger_sampling = _ext["ledger"].advisor_sampling == {"enabled": True, "interval": "15m", "monitor_role_secret": "ledger-monitor"}
assert_ledger_no_advisor = "advisor" not in _ext["ledger"]
assert_analytics_off = _only["analytics"].advisor.enabled == False
assert_analytics_no_sampling = "advisor_sampling" not in _only["analytics"]
