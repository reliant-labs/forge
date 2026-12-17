"""
Negative test — sampling an external database needs a pg_monitor role.
"""

# expect: ExternalDatabase 'ledger': advisor_sampling needs monitor_role_secret

import forge

output = forge.render(forge.Bundle {
    project = "shop"
    cluster_target = forge.ClusterTarget {cluster = "c", namespace = "shop-prod"}
    external_databases = [forge.ExternalDatabase {
        name = "ledger", service = "pgbouncer", database = "ledger", username = "ledger_ro", password_secret = "ledger-ro"
        advisor_sampling = forge.DatabaseAdvisorSampling {enabled = True}
    }]
})
