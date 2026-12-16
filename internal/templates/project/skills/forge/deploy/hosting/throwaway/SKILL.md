---
name: deploy/hosting/throwaway
description: Where a hosted deploy made only to try something goes (a smoke test, a probe, a demo, a sandbox for a guide): an organization kept for throwaway deploys, never the one holding the team's real apps. Signed in to Reliant, `RELIANT_FORGE_ORG=<org id> reliant forge env deploy <env>` deploys into that org for one command (the minted token acts there); every later command on the app takes the same variable; `--org` does not do this. Tear it down when done with `forge app teardown`.
---

# Throwaway deploys: a sandbox org, not your team's

A deploy made only to try something (a smoke test of a forge feature, a probe,
a demo, a sandbox for a guide you are writing) goes to an organization kept for
throwaway deploys, never to the one that holds the team's real apps. There it
is one more app, and one more project, that a person has to find and delete by
hand.

## Deploy into the sandbox org

Signed in to Reliant (a Reliant agent's shell, or `reliant forge …` in a
terminal), name the org for one command:

```bash
RELIANT_FORGE_ORG=<sandbox org id> reliant forge env deploy prod
```

forge mints its token through Reliant's credential helper, and the helper mints
it in the org the variable names. You must be a member of that org; your
permissions there are the ones that apply. Nothing else changes: your session,
the daemon and other commands keep their own org.

Every later command on that app takes the same variable, or it acts in your
default org and does not find the app:

```bash
RELIANT_FORGE_ORG=<sandbox org id> reliant forge env status prod
RELIANT_FORGE_ORG=<sandbox org id> reliant forge obs check prod --wait --json
RELIANT_FORGE_ORG=<sandbox org id> reliant forge app teardown
```

`--org` on `forge env deploy` does not do this: it picks the owner of a project
that a person's own `forge login` creates, and is refused for a token that
already acts in one org (which the helper's token is).

Without Reliant, an org token minted in the sandbox org does the same, set as
the env's token variable (`FORGE_CONTROL_PLANE_TOKEN` by default):
`forge cloud token create --org <sandbox org id> --name smoke --scopes
deploy:read,deploy:write`.

## When you are done

Tear the app down: `forge app teardown` deletes every env, so nothing runs or
bills. Do it even where the sandbox deletes idle apps on its own; that is a
backstop for the deploys nobody cleaned up, not the plan.

Pick an app name (forge.yaml `name`) that says what it is for (`kvs-smoke`,
`guide-static-site`): a sandbox shared by many agents is read by name.
