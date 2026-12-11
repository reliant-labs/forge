"""
Negative test — an executor that talks to a control plane needs the org id
its token is bound to, and forge records it nowhere, so it must be declared.
The refusal names where to find it and the opt-out.
"""

# expect: needs the org id
# expect: prints `organization <id>`
# expect: executor = False

import forge

_gpu = forge.ClusterTarget {cluster = "gke_acme_h100", namespace = "forge-ml", connected_cluster = "h100"}

output = forge.render(forge.Bundle {
    project = "acme"
    env = "prod"
    cluster_target = _gpu
    control_plane = forge.ControlPlane {endpoint = "https://cp.example.com"}
    ml_stacks = [forge.MLStack {
        cluster = _gpu
        remediation = forge.Remediation {executor = forge.RemediationExecutor {image = "r.example/forge-ml-remediator@sha256:" + "c" * 64}}
    }]
})
