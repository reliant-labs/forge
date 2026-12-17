"""
Negative test — advisor sampling runs on one of a few intervals.
"""

# expect: DatabaseAdvisorSampling.interval '2m' is not one of

import forge

output = forge.render(forge.Bundle {
    project = "shop"
    cluster_target = forge.ClusterTarget {cluster = "c", namespace = "shop-prod"}
    databases = [forge.ManagedDatabase {name = "app", advisor_sampling = forge.DatabaseAdvisorSampling {interval = "2m"}}]
})
