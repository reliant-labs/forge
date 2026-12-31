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

This is a prerequisite, not approval to lift the refusal. The public hooks
pipeline now diagnoses a missing adopted workspace `src/lib/connect.ts` and
explains that the app must provide `connectClient` and route imported services;
it never creates a fallback. A file's existence does **not** establish that its
exports typecheck or that it routes correctly, so the workspace refusal remains
in place even when the file exists. Strict pipeline tests cover both cases;
they are not a successful end-to-end `forge generate` test.

Proposed narrow starter policy for future workspace support: never create an
imported starter test in an adopted workspace automatically; report that it was
withheld and name the `setTransport`, `mockTransport` and test-dependency
requirements for an app-owned test. Preserve any existing starter unchanged.
Leave non-workspace behavior untouched. This is a proposal, not implemented
while workspace generation is blocked.

Remaining work:

- Drive actual public generation for adopted workspace frontends with existing
  compatible production seams and no inferred origin. Typecheck the seam and
  verify Next, Vite, and native support separately.
- Implement and test the explicit starter policy, including missing or partial
  test seams and dependencies. The seeded starter and test seam here are
  ownership sentinels, not evidence that generated starter tests compile.
- Exercise same-FQN imports in separate frontends and QueryClients, exclusions,
  repeated public generation, and cache invalidation for changed imported
  modules and frontend manifests. A shared QueryClient with the same FQN and
  different origins is not proven isolated and needs a separate key design.
- Typecheck and test the compatible owned connect exports and scoped and
  unscoped routing with real production-shaped frontend seams; the minimal
  fixture uses TypeScript `any` to focus on runtime behavior.
