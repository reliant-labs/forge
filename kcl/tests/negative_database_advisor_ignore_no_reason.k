"""
Negative test — an accepted advisor finding says why.
"""

# expect: needs a reason

import forge

output = forge.render(forge.Bundle {
    project = "shop"
    cluster_target = forge.ClusterTarget {cluster = "c", namespace = "shop-prod"}
    databases = [forge.ManagedDatabase {
        name = "app"
        advisor = forge.DatabaseAdvisor {ignore = [forge.DatabaseAdvisorIgnore {rule = "db-advise-bloat", relation = "events", reason = " "}]}
    }]
})
