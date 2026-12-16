"""
Positive test — a ClientApp's association inputs: the team id, per-env
fingerprints (a literal, or "debug" for this machine's keystore) and the
associated site render only when declared, and an app with a universal link
and no inputs renders none of them.
"""

import forge

_fp = "AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99"

output = forge.render(forge.Bundle {
    project = "demo"
    env = "dev"
    client_apps = [
        forge.ClientApp {
            name = "corewake"
            platform = "react-native"
            app_id = "com.corewake.app"
            universal_link = "https://links.corewake.dev/auth/handoff/callback"
            apple_team_id = "23P64LQTZD"
            android_cert_fingerprints = ["debug", _fp]
            associated_site = "web"
        }
        forge.ClientApp {name = "plain", platform = "react-native", app_id = "com.corewake.plain", universal_link = "https://links.corewake.dev/auth/handoff/callback"}
    ]
})

_a = {a.name: a for a in output.client_apps}
assert_inputs_render = _a.corewake.apple_team_id == "23P64LQTZD" and _a.corewake.android_cert_fingerprints == ["debug", _fp] and _a.corewake.associated_site == "web"
assert_undeclared_inputs_absent = "apple_team_id" not in _a.plain and "android_cert_fingerprints" not in _a.plain and "associated_site" not in _a.plain
