---
name: deploy/external/rollback
description: Rolling back a forge.OnExternal workload — deploying an earlier release re-runs `deploy` with its image or file; the per-platform table (Supabase, Vercel, Fly, Render, TestFlight, Play); the copy of each declared output's bytes the cut keeps (platform registry or this machine's ledger) so a rollback runs from any checkout; `keep_copy = False`; and `irreversible`, judged per workload after `--target` deploys.
applies: any
---

# Rolling back an `OnExternal` workload

Rolling back is deploying an earlier release, as for every runtime:
`forge env deploy prod <previous release>` (`direction BEHIND` in the plan,
refused below the env's rollback floor, `deploy/rollback-floor`) runs `deploy`
again with that release's image (`FORGE_IMAGE` at its digest) or file
(`FORGE_ARTIFACT_*`). There is no separate `rollback` hook. Per platform:

| Preset | Rolling back |
|---|---|
| `fly.App`, `render.Service`, any image workload | redeploys the earlier digest |
| `supabase.Functions`, `vercel.Project` | redeploys the earlier bundle, from the copy the cut kept (below) |
| `testflight.Upload`, `googleplay.Upload` | **refused** (`irreversible`): the store refuses a build number it has seen |

**The cut keeps a copy of every declared output's bytes**, so a rollback runs
from any checkout, including a clean CI one that never built the release. An
env whose ledger is a control plane keeps it in the platform registry, as an
OCI artifact in `<registry>/<org>/<project>/<workload>-files` whose one layer
is the file itself (the layer's digest is the release's integrity). Any other
env keeps it in this machine's ledger (`~/.forge/ledger/<project-id>/files/`),
the only machine that env deploys from. The cut prints where each copy went,
and `forge env releases show <env> <v>` lists it in the `COPY` column. A deploy
whose checkout does not hold the release's bytes fetches the copy by hash and
verifies it, so `FORGE_ARTIFACT_FILE` is that release's file under its own
name, and says so first (`note: … FORGE_ARTIFACT_FILE is the release's copy`).
A dry run fetches nothing.

No copy is kept for an output that declares `keep_copy = False` (your
pipeline publishes it: record where with `uri_cmd` and have the hook fetch
`FORGE_ARTIFACT_URI`). Irreversible workloads keep copies too: a forward
promotion from a clean runner still needs the release's bytes. A registry that
refuses the copy (a size limit, a registry that takes only images, a
repository that must exist first) does not fail the cut: the copy is kept on
this machine instead, and the cut prints why and the fix. When no copy can be
reached, `FORGE_ARTIFACT_FILE` is empty and the deploy warns with the reason
before the hook runs. A release cut before forge kept copies has none.

`irreversible = "<why>"` on any `OnExternal` declares that a shipped artifact
can never be taken back. A deploy that would hand the workload an EARLIER
release's artifact than the one it runs is then refused before anything is
written (exit 1, `--json` `error_reason: irreversible_rollback`), with the
scoped deploy that rolls back the rest of the env as its `next_actions`
(`forge env deploy prod <previous> --target <the others>`); ship a newer build
of the app instead. It is judged per workload, against the release each one
runs by the env's promotion history: after `--target` deploys, the app may run
a newer release than the one the env is bound to, and a whole deploy of the
bound release is then refused for it. A workload whose artifact is the same in
both releases moves nothing and is admitted.
