"""
Supabase as a forge.OnExternal preset: forge records, promotes and gates the
release; the Supabase CLI ships it.

    import forge
    import forge.platforms.supabase

    edge = fw.Workload {
        name = "edge-functions"
        kind = "service"
        build = forge.ShellBuild {
            cmd = "deno task check && tar czf dist/functions.tgz supabase/functions"
            outputs = [forge.BuildOutput {path = "dist/functions.tgz", version_cmd = ["git", "rev-parse", "--short", "HEAD"]}]
        }
    }
    # deploy/kcl/prod/main.k
    wl.edge | {runtime = supabase.Functions {project_ref = "abcdefghijklmnopqrst"}}

`supabase.Functions` IS a forge.OnExternal: every OnExternal field (`status`,
`health`, `env`, `working_dir`, `timeout`, ...) can be set beside its own, and
`deploy` can be replaced outright. The CLI reads SUPABASE_ACCESS_TOKEN from the
inherited environment (set it in CI, never in `env`, which is literal KCL).

No `status` is set: Supabase versions each function itself and reports
nothing forge's release can be compared with, so `forge env verify` reports
the workload unverified rather than guessing. A project that stamps its build
into a function can add a `status` that prints {"version": ...}
(`deploy/external`).

Database migrations are not this preset's: `supabase db push` is a deploy
step of its own, ordered before the workloads that need it.
"""
import regex
import forge

schema Functions(forge.OnExternal):
    """Deploys Supabase Edge Functions with `supabase functions deploy`."""
    # The project's ref: the subdomain of <ref>.supabase.co.
    project_ref: str
    # The functions to deploy; empty deploys every function in the project's
    # supabase/functions directory.
    functions: [str] = []
    # The directory that holds `supabase/` (`--workdir`); "" is the hook's
    # working_dir (the project root by default).
    workdir: str = ""
    # Bundle through the Management API instead of Docker, so a CI runner
    # needs no Docker daemon.
    use_api: bool = True
    # Delete functions the project has that the checkout does not.
    prune: bool = False

    deploy = ["supabase", "functions", "deploy"] + functions + ["--project-ref", project_ref] \
        + (["--workdir", workdir] if workdir else []) \
        + (["--use-api"] if use_api else []) \
        + (["--prune"] if prune else [])

    check:
        regex.match(project_ref, r"^[a-z0-9]+$"), \
            "supabase.Functions.project_ref '${project_ref}' is not a project ref: the lowercase id in <ref>.supabase.co"
        all f in functions { regex.match(f, r"^[A-Za-z0-9_-]+$") }, \
            "supabase.Functions.functions names ${[f for f in functions if not regex.match(f, r'^[A-Za-z0-9_-]+$')]}: a function is a directory name under supabase/functions"
