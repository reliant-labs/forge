"""
Negative test — an advisor rule's severity is error, warn, info or off.
"""

# expect: DatabaseAdvisor.rules values are one of

import forge

output = forge.render(forge.Bundle {
    project = "shop"
    cluster_target = forge.ClusterTarget {cluster = "c", namespace = "shop-prod"}
    databases = [forge.ManagedDatabase {name = "app", advisor = forge.DatabaseAdvisor {rules = {"db-advise-bloat": "fatal"}}}]
})
