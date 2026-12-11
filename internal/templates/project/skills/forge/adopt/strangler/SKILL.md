---
name: adopt/strangler
description: Grow forge-native code beside a legacy app you will not rewrite (the strangler fig) — a forge Go project becomes the deploy home and declares the legacy app as one more workload built from its own Dockerfile (a path or a pinned forge.GitSource), so both share one project's envs, releases, dashboards, delivery policy and obs check; splitting traffic (the legacy app's edge or proxy with forge.WorkloadURL, or forge.HTTPRoute on a cluster you run), one trace across both, shared sign-in, who owns which tables, and retiring the legacy workload. Rung 4 of adopt/any-stack.
emit: both
applies: any
---

# Adopt: grow beside the legacy app

Rung 4 of `adopt/any-stack`. The legacy app keeps running as it is. New
features are written in forge's Go stack (proto → Connect API, an ORM
projected from SQL migrations, typed frontend hooks, scaffolded tests), and
the two share **one project**: the same envs, the same releases, the same
dashboards, the same gates. Endpoints move over one group at a time, or
never: a legacy app that stops growing can stay.

Best from rung 2 or 3 (the legacy app already deploys through forge). From
rung 0 or 1 it works too; the legacy app then joins the project's envs as
the last step below.

## The shape: the new project is the deploy home

```
orders-api/                    ← forge project (forge project new): the new code
  proto/, internal/, db/migrations/
  deploy/kcl/workloads.k       ← declares its own workloads AND the legacy app
  deploy/kcl/{dev,staging,prod}/main.k
legacy app                     ← its repo or directory, its Dockerfile, untouched
```

```bash
forge project new orders-api --service order --envs dev,staging,prod
```

**Give it the legacy project's name** if the legacy app already has a forge
project (`forge.yaml`'s `name:`, from `obs init` or `--kind app`): the name
is the project's identity, so envs, the release ledger and dashboards carry
over. Otherwise any name.

Then declare the legacy app as one more workload, built from its own
Dockerfile (`deploy` calls this "Code forge has no kind for"):

```python
# deploy/kcl/workloads.k (beside the scaffolded workloads)
legacy = fw.Workload {
    name = "legacy"
    kind = "service"
    image = "legacy"
    # Its repo at a pinned ref; or context = "../legacy" in a monorepo.
    build = forge.DockerBuild {context = forge.GitSource {repo = "github.com/acme/legacy", ref = "v41.2.0"}}
    ports = [fw.Port {name = "http", port = 3000, expose = True}]
    env = {PORT = "3000", ORDERS_URL = forge.WorkloadURL {workload = "api"}}
    probes = tiers.Probes {tcp = True}
}
```

Bind it in each env like the project's own workloads: `_hosted(wl.legacy)`
on Reliant Cloud, or `wl.legacy | {runtime = forge.OnExternal {…}}` where the
team's Helm or ECS keeps deploying it (`deploy/external`). If it migrates its
own schema, declare its `migrate` job too (`adopt/deploy` has the template).
`ORDERS_URL` above names the new service's workload (`api` in a scaffolded
project). `forge.WorkloadURL` is resolved per env: by the control plane when
both are hosted, else at render from what the env declares (a route, a
domain), and refused when it cannot be; then pass the URL as a literal.

What sharing one project buys, concretely:

| | Before | After |
|---|---|---|
| Release | two pipelines, two version schemes | one release pins both digests; staging's exact bytes reach prod |
| `forge obs check` | judges each app alone | judges both in the same windows after one promotion |
| Delivery policy | the legacy app ungated | `health_gate`, `required_gates`, `vuln_gate` apply to both (`deploy/delivery-policy`) |
| Dashboards, issues | two places | one project; a trace that crosses both is one trace |

A release now builds and pins the legacy image too, from the `ref` you
pinned: move the `ref` when the legacy app ships a change.

## Splitting traffic

| Where the apps run | How a path reaches the new service |
|---|---|
| Reliant Cloud, or anywhere with a proxy in front | the legacy app's own edge or router forwards `/orders/*` to the new service's URL (`forge.WorkloadURL` into its env) — no change for clients |
| a cluster forge renders routes for | a `forge.HTTPRoute` per path prefix, `workload = "api"` for the new one and `workload = "legacy"` for the rest (`deploy/routes`) |
| clients you control (a mobile or web app) | they call the new service's URL for the new features |

Move one endpoint group at a time: route it, watch `forge obs check` and the
new service's issues, then delete the legacy code path.

## Making the two behave as one

- **One trace.** Both propagate W3C `traceparent` on every outbound call
  (forge's Go does by default; the legacy app needs its OpenTelemetry HTTP
  instrumentation, `adopt/monitoring`). Then `forge obs traces` shows one
  request across both.
- **One sign-in.** The new service accepts the legacy app's tokens: point its
  issuer at the legacy identity provider (`auth/external-provider`, a config
  change for any OIDC issuer, Supabase and Auth0 included).
- **Each side owns its tables.** The new service's schema lives in its own
  `db/migrations` and its own database; it reads legacy data through the
  legacy API (or a read-only role), never by writing legacy tables. A shared
  table has two migration tools and no owner.
- **Errors in one shape.** The legacy app logs failures at ERROR with
  `exception.*`; forge's Go does already. Then issues from both group the
  same way.

## Retiring the legacy app

When no route reaches it: remove its routes, then its `fw.Workload` and
`migrate` job, then its database binding (a managed database is retained,
not dropped, when its declaration goes). Its releases stay in the ledger.
That is rung 5 (`migration`), reached one endpoint group at a time.

## When not to do this

- The legacy app is a Go server: adopt it in place instead
  (`forge project new --in-place --kind service`, `// forge:unmanaged` on
  services whose handlers still live elsewhere: `migration-service`).
- The new code needs nothing from forge's Go stack: add a workload with a
  Dockerfile (`adopt/deploy`) and stay on rung 3.
- Several repositories with their own teams: `deploy/polyrepo` (a shared
  envs repo) fits better than one deploy home.

## Where you stand

**What you have now:** new features in a generated, typed, tested stack;
the legacy app in the same envs, releases, gates and dashboards; traffic
moving over at the pace the team picks.

**What the next rung adds:** rung 5 retires legacy code paths one at a time
until the legacy workload has nothing left to serve.

**What staying here costs:** two codebases and two styles, permanently; the
legacy image is rebuilt or reused per release; every boundary call is a
network hop to keep traced and authenticated.
