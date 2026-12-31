# Imported workspace hooks: runtime proof and remaining gate

The workspace rejection remains in place. `TestImportedWorkspaceRuntime` uses
Buf, the actual Forge descriptor pass and hook emitters, locally generated
protobufs, and Vitest against this checkout's web runtime. In a minimal adopted
web fixture, the project and imported `GetThing` hooks use distinct FQNs,
respond through independently instrumented local transports, retain distinct
existing cache keys, and honor a scoped transport override. The fixture checks
that the existing local connect module, test seam, starter test, and shared
barrel are unchanged by two imported-emitter runs.

From the Forge checkout, install Buf, then run:

```sh
(cd web-runtime && npm ci)
FORGE_TEST_IMPORTED_WORKSPACE_RUNTIME=1 go test ./internal/cli -run '^TestImportedWorkspaceRuntime$' -v
```

The test skips in short mode and unless explicitly opted in; when opted in, it
fails if Buf or the pinned local test dependencies are missing. It does not
install packages or use a remote endpoint. Web-runtime hosts the actual runtime
modules and the Vitest installation exercised here; its lockfile also pins the
protobuf compiler plugin used to build the fixture. The fixture deliberately
invokes the lower-level imported emitter, not the guarded public generation
pipeline.

This is a prerequisite, not approval to lift the refusal. Remaining work:

- Drive public generation for adopted workspace frontends, requiring an existing
  production connect seam with an actionable missing-seam diagnostic and no
  inferred origin. Verify Next, Vite, and native support separately.
- Decide and test an explicit starter-test policy for missing or partial test
  seams and dependencies; preserve existing owned files and non-workspace
  behavior. The seeded starter and test seam here are ownership sentinels, not
  evidence that generated starter tests compile.
- Exercise same-FQN imports in separate frontends and QueryClients, exclusions,
  repeated public generation, and cache invalidation for changed imported
  modules and frontend manifests. A shared QueryClient with the same FQN and
  different origins is not proven isolated and needs a separate key design.
- Typecheck and test the compatible owned connect exports and scoped and
  unscoped routing with real production-shaped frontend seams; the minimal
  fixture uses TypeScript `any` to focus on runtime behavior.
