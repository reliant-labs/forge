"""
Negative test — a large table is larger than a small one.
"""

# expect: must exceed small_table_rows

import forge

output = forge.render(forge.Bundle {
    project = "shop"
    cluster_target = forge.ClusterTarget {cluster = "c", namespace = "shop-prod"}
    databases = [forge.ManagedDatabase {name = "app", advisor = forge.DatabaseAdvisor {large_table_rows = 100, small_table_rows = 1000}}]
})
