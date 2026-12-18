"""
Positive test — omitted ports keep the numeric 3000 contract for both native
and browser frontends. Native frontends explicitly opt into automatic Metro
selection with port = 0; pinned ports are rendered verbatim.
"""
# kcl-args: env="dev"

import forge

output = forge.render(forge.Bundle {
    project = "acme"
    env = "dev"
    lifecycle = "local"
    frontends = [
        forge.Frontend {name = "mobile", path = "frontends/mobile", type = "rn", runtime = forge.OnHost {}}
        forge.Frontend {name = "auto", path = "frontends/auto", type = "rn", port = 0, runtime = forge.OnHost {}}
        forge.Frontend {name = "pinned", path = "frontends/pinned", type = "rn", port = 8090, runtime = forge.OnHost {}}
        forge.Frontend {name = "web", path = "frontends/web", type = "vite", runtime = forge.OnHost {}}
    ]
})

_by_name = {f.name: f for f in output.frontends}

_legacy = forge.Frontend {name = "legacy", path = "frontends/legacy", type = "rn"}
assert_rn_kcl_default_is_numeric = _legacy.port + 1 == 3001 and "${_legacy.port}" == "3000"
assert_rn_rendered_default_is_3000 = _by_name["mobile"].port == 3000
assert_rn_auto_port_is_zero = _by_name["auto"].port == 0
assert_rn_declared_port_is_kept = _by_name["pinned"].port == 8090
assert_browser_default_is_3000 = _by_name["web"].port == 3000
