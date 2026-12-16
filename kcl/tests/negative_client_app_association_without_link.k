"""
Negative test — signing identities bind an app to the host of its universal
link, so declaring them with no universal_link says nothing and is refused.
"""

# expect: bind the app to the host of its universal_link, so set universal_link

import forge

output = forge.render(forge.Bundle {
    project = "demo"
    env = "prod"
    client_apps = [forge.ClientApp {name = "corewake", platform = "react-native", app_id = "com.corewake.app", apple_team_id = "23P64LQTZD"}]
})
