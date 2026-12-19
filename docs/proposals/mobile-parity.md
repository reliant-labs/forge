# Plan: forge mobile (Expo / React Native) frontends to parity with web

Status: DRAFT plan, no code. Written 2026-12-17 against the mobile stack top
`a5e7b9ae6` (feat/mobile-s5-universal-links, merge-base with origin/main
`b457eade0`). Paths are relative to the forge repo root. The mobile foundation
stack this builds on is forge #3659 → #3676 → #3679 → #3687 → #3691 (GitHub
stack #3677), plus control-plane #5277 and #5276.

Tags: **[v]** checked in the tree; **[u]** unverified, the slice must confirm it
before building on it.

## Decisions (owner, 2026-12-17)

These supersede the matching recommendations and open questions below.

1. **Sign-in is an explicit opt-in: `ClientApp.sign_in: bool`, default `False`.**
   Not every mobile app needs sign-in, so neither placement (`Bundle` vs
   `Observability`) nor `platform == "react-native"` turns it on. Only
   `sign_in = True` puts an app in the handoff allowlist, `BUILTIN_AUTH_PAGES`
   and hosted `identity.client_apps`. `redirect_path` without `sign_in = True`
   is a load error naming the fix. `universal_link` stays independent: it also
   serves plain deep links and drives the association files. The Expo scaffold
   writes `sign_in = True` and grows the broker only for that app. This is
   additive (new optional field) and restores main's meaning for
   `Observability.client_apps`. See P0a.
2. **Codemods go in slice 1** (P0b). The owner preferred a separate PR unless
   slice 1 has a concrete benefit, and it does. The bot squash-merges one PR at
   a time with no merge queue, so a release cut between slice 1 and a separate
   codemod PR would ship the template changes without their codemods. That
   breaks the repo rule ("same PR or right after"). One of the codemods is the
   web dev-log forged-line fix, which matters to every web project.
3. **Deploys follow the industry standard: one env per stage, with both
   platforms in it.** EAS (build profiles and update channels per environment),
   fastlane and the stores all model it this way. `dev` / `staging` / `prod`
   each hold the iOS and the Android app, with release tracking **per app**
   (each store has its own build number, review and staged rollout). This
   replaces the `adopt/mobile-app` skill's "one env per platform"; B2 rewrites
   that advice. B2 must first confirm whether forge can record and promote a
   release per ClientApp within one env **[u]**. If it can't, that is B2's
   first, additive deliverable.
4. **CI device checks (checked 2026-12-17).** forge's CI has **no macOS
   runner**: 12 self-hosted runners, all Linux, plus GitHub-hosted
   `ubuntu-latest` and one `windows-latest` job (`ci.yml`). forge is a
   **public** repo, so GitHub-hosted `macos-latest` runners are free to add.
   Proposal: Android Maestro flows on `ubuntu-latest` (KVM emulator), and iOS
   Maestro flows on `macos-latest`, nightly first and gating later per the lint
   rollout practice. Until then, device checks stay manual acceptance.

## Summary

- **Phase 0 must land on the stack before it is marked ready:**
  (a) `Observability.client_apps` must stop opting apps into sign-in;
  (b) template-fix codemods for the owned templates the stack changed.
- After that, phases are ordered by user value. A mobile app's user value is
  production first, and forge's generated screens are starter code that gets
  rewritten (forge rule). So the order is: telemetry (Phase 2), then per-env
  config and shipping (Phase 3), then the native component set (Phase 4), CRUD
  screens and nav (Phase 5), and mocks and scenarios (Phase 6).
- Architectural stance:
  - EAS, Xcode, Gradle and fastlane stay the user's tools. forge declares the
    work in KCL, runs the user's command, and records the exact bytes. It adds
    **no new verb** for building or shipping: `forge.ShellBuild` +
    `forge.BuildOutput` + the `testflight`/`googleplay` presets already exist
    **[v]**.
  - Telemetry logic goes in the versioned runtime package. Wiring files stay
    thin and owned, so fixes reach users through a dependency bump rather than
    codemods.
  - Registries (nav, mocks) become generated static barrels, because Metro has
    no `import.meta.glob`.
- Risk: **Medium**. Phase 0 touches a public KCL field's meaning. Phase 3
  touches release semantics. Everything after it is additive.

---

## Phase 0 — before the stack is marked ready

### P0a. Only `Bundle.client_apps` or explicit sign-in fields sign an app in

> **Superseded by Decision 1:** the owner chose the explicit `sign_in: bool`
> field (the "Alternative argued" below). The defect analysis and the
> verification list still apply. Replace "legacy-only RN app" and "Bundle RN
> app" with "app without / with `sign_in = True`".

**Defect [v].** `kcl/render.k:1324-1326`:

```
_client_app_signs_in = lambda a: any -> bool {
    a.platform == "react-native" or a.frontend != "" or a.universal_link != "" or a.redirect_path != ""
}
```

This predicate is applied to `_all_client_apps(b)` (`render.k:3290-3295`), which
merges in the legacy `Observability.client_apps`. `forge.ClientApp` shipped on
main on 2026-12-14 in #3570 (ee9e1bb96) as a telemetry-only declaration. An
existing env with `observability.client_apps = [ClientApp{platform =
"react-native", …}]` would, on upgrade, silently start doing all of this:

1. allowlist `<app_id>:/auth/handoff/callback` in the broker's
   `HANDOFF_REDIRECTS` (`_handoff_scheme_redirects` → `_handoff_env`,
   `render.k:1328-1357`);
2. turn on `BUILTIN_AUTH_PAGES` when there is no web frontend
   (`render.k:1356`);
3. on hosted identity, put the app in `identity.client_apps`
   (`_idn_signing_apps`, `render.k:1740`, used at `:2125`). Deploys are
   fail-closed, so this can **fail a deploy that passed before**. An old
   control plane is also refused before any write (slice 4);
4. be refused at load when two legacy react-native apps share an `app_id`
   (`kcl/schema.k:11466`, `internal/envdoc/lower.go:216-226`). That is a new
   refusal on a field that is already shipped.

The docstring at `kcl/schema.k:9787-9789` even says so ("an app declared only
there reports as before and also signs in").

**Fix (user-decided; interpretation stated so a reviewer can object).** An app
signs in when either:

- it is on `Bundle.client_apps` with `platform == "react-native"` (that keeps
  the `Bundle` docstring example and the scaffold's declaration,
  `internal/cli/scaffold/frontend_kcl.go:220`, working); or
- it declares an explicit sign-in field (`frontend`, `redirect_path`,
  `universal_link`), on either list.

A legacy-only app without those fields is telemetry-only, exactly as on main.

The concrete changes:

- Replace the per-app predicate with a bundle-level
  `_signing_client_apps(b)`. Use it in `_handoff_scheme_redirects`,
  `_idn_signing_apps` / `_idn_client_apps_rendered`, and the
  `_idn_login_origin_workload` call (`render.k:2074`). `_all_client_apps` stays
  for telemetry facts (`render.k:3355`, `:4497`).
- Restrict the app_id-uniqueness check to signing apps in BOTH places:
  `schema.k:11466` and `envdoc/lower.go:216-226`. The env-doc path and KCL must
  agree.
- Rewrite the `schema.k:9787` docstring. The `Observability.client_apps`
  deprecation text and the v1.35.0 migration skill must say one more thing:
  moving a telemetry-only react-native app onto `Bundle.client_apps` turns
  sign-in on. That consequence comes with placement-based defaults.

**Alternative argued.** A new `sign_in: bool` field, with sign-in purely
explicit and independent of placement.

- For: least privilege, and moving an app between lists never changes
  behaviour. A private-use scheme is not owned by the app, so an allowlisted
  redirect nobody uses is attack surface; PKCE mitigates it, but does not make
  it zero.
- Against: one more field on a public schema, and the scaffold already writes
  `frontend =`, so explicit is already the common case.
- Not adopted because the user decided the fix. It is listed here so the
  slice-2 PR can mention it. It is additive and can be added later without
  breaking anything.

**Semver.** This restores main's meaning for a public field, so it is a fix and
not a break. `Bundle.client_apps` is unreleased (it exists only in the stack),
so its semantics are still free to set.

**Where.** The predicate is from slice 2 (f1685b41f) and `_idn_signing_apps` is
from slice 4 (4d4916ae4) **[v]**. Fix each in the slice that owns the code, as
the briefing's practice says, then restack s2→s5. Size **S** (~150 LOC
including tests).

**Verify.**

- `kcl/tests/positive_*` fixtures:
  - a legacy-only RN app renders no `HANDOFF_REDIRECTS`, no
    `BUILTIN_AUTH_PAGES` and no `identity.client_apps`;
  - a legacy app with `redirect_path` signs in;
  - a `Bundle` RN app signs in.
- A negative→positive flip: two legacy RN apps sharing an `app_id` with no
  sign-in fields are accepted again.
- **Main-compat guard (new test):** every `kcl/tests/positive_*.k` that exists
  at the merge-base renders byte-identically on the stack, unless the fixture is
  on an explicit allowlist with a reason. This catches the next silent meaning
  change.
- Run `internal/cli/signin_handoff_e2e_test.go` and
  `mobile_consumer_conformance_e2e_test.go`.
- Device: re-run the iOS-sim private-scheme sign-in (Bundle placement); no
  change is expected.

### P0b. Template-fix codemods for the owned templates the stack changes

Repo rule: a fix to a scaffold-once or edited Tier-2 template ships a
`registerTemplateFix` codemod (`internal/codemod/templatefix.go:76`) keyed to
`NEXT_VERSION` (v1.35.0), unless the change is cosmetic. Every RN, shared and
web devlog file below carries the scaffold-once "yours" banner or is classed
owned (`internal/linter/scaffolds/banners.go:513-522` **[v]**). The stack changes
70 template files (`git diff --stat b457eade0 a5e7b9ae6 -- internal/templates`).
Each falls in one of three classes:

| Change                                                                                                                                   | Files                                                                                                                                                  | Class                                                                                                                                                                    | Reason                                                                                                                                                                                                                                                                                                                                                                                                                                                                                        |
| ---------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Web dev-log **line-forging fix**: `sanitize()` and a per-line `[browser:level]` prefix                                                   | `nextjs/src/app/%5F_forge/log/route.ts`, `vite-spa/src/lib/devlog-plugin.ts`                                                                           | **Codemod (rewrite)**                                                                                                                                                    | A security fix to every existing web project. A client `\n` can forge `[browser:error]` / `[up]` lines that agents grep (forge rule 5). The old `formatEntry` is a small exact-match block.                                                                                                                                                                                                                                                                                                   |
| Shared hooks import the portable `/interceptors` entry, plus `userMessage` → `normalizeError`                                            | `shared/src/hooks/use-api-{query,mutation}.ts`, `use-join.ts`, `use-query-resource.ts`, `use-optimistic-mutation.ts`, `shared/src/lib/query-client.ts` | **Codemod (rewrite)**, scoped to RN frontends and `packages/hooks`                                                                                                       | The root barrel drags browser-only modules into Metro bundles (comment at `query-client.ts:2-5`). The import lines are exact-match. `./interceptors` has been exported by web-runtime since at least 0.13.19 **[v]**, and the templates pin `^0.13.0`, so the rewrite needs the lockfile at ≥0.13.19 (the codemod checks it and leaves a Next note otherwise). Web frontends gain nothing, so leave them alone; if `userFacingMessage` differs from `userMessage` it is a copy change on web. |
| Workspace `packages/hooks/src/transport.ts`: forwarding transport (import no longer calls `getApiTransport`)                             | `internal/generator/frontend_workspaces.go:455-508` output                                                                                             | **Codemod (rewrite)**                                                                                                                                                    | A correctness bug ("also on main", briefing). The old body is generator output, so it is exact-matchable. The playbook text already exists (v1.35.0 SKILL §1).                                                                                                                                                                                                                                                                                                                                |
| ui-native `input.tsx` ref fix                                                                                                            | `packages/ui-native/src/components/input.tsx` (`pkg/components/native/components/input.tsx`, test `TestInputForwardsVersionNeutralRef`)                | **Codemod (rewrite)** if the old file is a byte-identical render, else Next                                                                                              | A React 19 ref correctness fix in an owned copy.                                                                                                                                                                                                                                                                                                                                                                                                                                              |
| `metro.config.js` resolver and port fixes (Metro 8081, TS extension retry, devlog receiver)                                              | `react-native/metro.config.js`                                                                                                                         | **Codemod, whole-file replace only when byte-identical to the v1.34.0 render AND `expo` ≥ 58 in package.json**; otherwise **advise** (Next, naming the playbook section) | The SDK-58 config is not valid on SDK 52, so the rewrite is gated on the upgrade having happened.                                                                                                                                                                                                                                                                                                                                                                                             |
| Expo SDK 52 → 58, dependency pins                                                                                                        | `react-native/package.json`, `pnpm-workspace.yaml`                                                                                                     | **Playbook only** (v1.35.0 `native-sdk` skill), plus an **advise-only** codemod that names the file                                                                      | Never stand in for another tool: `npx expo install --fix` / Expo's upgrade guide own dependency resolution. package.json is the file users edit most, so exact-match rewrites would almost never fire, and a wrong guess breaks installs.                                                                                                                                                                                                                                                     |
| `tsconfig.json` drops `.expo/types` includes, plus the `eslint.config.cjs` lines                                                         | RN                                                                                                                                                     | **Classify in the slice**: if it fixes a `tsc`/lint failure on SDK 58, an exact-match one-line codemod; otherwise none (cosmetic)                                        | Unverified which it is **[u]**.                                                                                                                                                                                                                                                                                                                                                                                                                                                               |
| Native sign-in, devlog, query-lifecycle, `expo-dev.cjs`, `with-forge-links` plugin, jest harness, `app/_layout`, `app/index`, `app.json` | RN                                                                                                                                                     | **Playbook only** (`native-sign-in`, `native-dev-loop` skills; `forge project rescaffold <file>`)                                                                        | These are **features**, not fixes to an old template: adopting sign-in is the user's decision. `growSignInForNativeFrontend` (`internal/cli/scaffold/frontend_signin.go`) grows the backend half on request.                                                                                                                                                                                                                                                                                  |

**Design.**

- Use one file per concern: `internal/codemod/templatefix_mobile.go` and
  `templatefix_devlog.go`.
- Each rewrite matches the **old render produced by main's templates at
  b457eade0**, frozen as testdata so the tests do not depend on git history.
- Use `candidatesFor` to find RN frontends (via the frontend inventory, not a
  directory guess) and `packages/hooks`.
- Use `ready` to tie each fix to the template feature it carries.
- The v1.35.0 migration skill gains one line per fix:
  `forge fix <name>` / `forge project upgrade`.

**Alternative argued.** Playbook-only for everything.

- For: the migration skill already explains each edit, and an agent applies it
  with judgment.
- Against: the repo rule exists because playbooks reach only projects whose
  agent reads them. `forge generate`'s Advise path names stale files on every
  uncached run, whatever the pin. The web devlog fix is security-relevant for
  every web project, including projects with no mobile frontend that would never
  open a mobile migration skill.
- Recommendation: codemods for the mechanical fixes, advise-only for the
  tool-owned SDK upgrade, playbook for features.

**Where.**

- Slice 1 owns these template changes (85bb63681 **[v]**), so put the codemods
  there and restack.
- Alternative: a new top-of-stack PR (s6). It costs less to restack, but the
  bot squash-merges PRs one at a time with no merge queue. A release cut between
  s1 and s6 would then ship the template changes without their codemods, which
  breaks the rule's "same PR or right after".
- Size **M** (~600 LOC including frozen fixtures).

**Verify.**

- Per-codemod table tests:
  - old render → new render;
  - an edited file → a Next note and no rewrite;
  - a disowned file is untouched;
  - a second run is a no-op.
- `task test -- ./internal/codemod/...`.
- End-to-end: scaffold a project with **v1.34.0** (`--frontend` web plus an RN
  frontend, workspaces layout), upgrade to the stack binary, and run
  `forge project upgrade`. Then:
  - `pnpm install`;
  - `npx expo export` (web);
  - `forge env up dev`;
  - grep `.forge/logs/dev/*.log` for a forged-line probe (`fetch
/__forge/log` with a `\n[up] x` payload); exactly one prefixed line is
    expected.
- Device: launch the upgraded app on the iOS sim and the Android emulator and
  confirm a query and a mutation error toast.

---

## Phase 1 — polish that can ride the stack

### M1. No "Unmatched Route" for the sign-in callback

**Cause [v].** expo-router has no route file for `/auth/handoff/callback`
(`src/lib/auth/redirect.ts:12`). The RN template has only `app/index`,
`app/sign-in` and `app/_layout`, and no `app/+not-found.tsx`. When the OS
delivers the callback URL as a deep link, expo-router finds nothing to render.
That happens on a cold start from a universal link, or when Android hands the
redirect to the app's task instead of the auth session.

**Design.**

- Add `app/auth/handoff/callback.tsx`. It completes the handoff if
  `handoff.ts` has a pending PKCE verifier for that `state`, and otherwise
  `<Redirect href="/" />` (the AuthGate takes over).
- Add `app/+not-found.tsx` with a neutral "Back home" screen.
- Universal links need the route at the link's path. A custom `redirect_path`
  needs one at that path too, so the scaffold renders the route from the
  ClientApp's `redirect_path` (default path when unset).

**Alternative argued.** Intercept the URL in `_layout` with
`Linking.addEventListener` and swallow it. Rejected because it fights the router
and still shows "Unmatched Route" for any other stray link.

**Semver.** None (new owned files). Riding the stack means it needs no codemod,
because nothing has been released.

**Slice.** A commit on slice 2 (it owns sign-in). Size **S**.

**Verify.**

- Jest: the route resolves a pending handoff, and redirects without one.
- Device: iOS sim
  `xcrun simctl openurl <sim> "<scheme>:/auth/handoff/callback?code=x&state=y"`
  lands on sign-in/home, not "Unmatched Route". Repeat on the Android emulator
  with `adb shell am start -a android.intent.action.VIEW -d …`, plus a
  cold-start universal link.

---

## Phase 2 — Telemetry (gap 5): crashes, errors, sessions, traces

**What web gets today [v].**

- HyperDX `@hyperdx/otel-web` driven by `@reliantlabs/forge-web-runtime/telemetry`
  (`initBrowserTelemetry`), wired by the generated `src/lib/otel_gen.ts`.
  It captures errors and rejections, console, fetch/XHR spans, web vitals,
  masked replay and page views.
- It sends to the same-origin `/_otel`. Dev relays exist: Next
  `startOtelRelay`, Vite `forgeOtelProxy()`. On hosted, the platform routes it.
  No secret ships, only the placeholder key `forge-browser-public`.
- Config comes from runtime `config.js` (`skills/forge/frontend-runtime/telemetry/SKILL.md`).
- Source maps are pushed as an OCI artifact and symbolicated by the control
  plane (`pkg/release/sourcemaps.go:9-40`).
- Browser RED feeds `obs check` (`pkg/obsquery/release_signals.go`).

**What mobile has.**

- `forge.ClientApp` with `release_health` (`kcl/schema.k:9747-9776`).
- `forge obs client-key` (`internal/cli/obs_client_key.go`), which mints a
  publishable write-only key and prints the OTLP endpoint.
- `obs check --client <app> --build N`, which judges crash-free sessions and
  users by adoption cohort (`internal/cli/obs_check_client.go`).
- A hand-written recipe skill, `observability/instrument/react-native`.
- **The scaffold sends nothing.** The only related item is the
  `@opentelemetry/api` dependency (`react-native/package.json.tmpl:26`). The
  `obs check --client` gate therefore has no data for a forge-scaffolded app.
- Rule: "the token never ships in an app"
  (`skills/forge/observability/instrument/SKILL.md:115-118`). Only the
  publishable key may be embedded.

**Design.**

- **Logic in a versioned package.** Add a new entry,
  `@reliantlabs/forge-web-runtime/native-telemetry`. It is DOM-free, like
  `/interceptors`, so Metro never pulls browser code. It implements the skill's
  recipe as a library:

  - an OTLP/HTTP-JSON log and trace exporter over `expo/fetch`, batched, with a
    flush on `AppState` background;
  - `ErrorUtils.setGlobalHandler` for ERROR or FATAL, plus unhandled
    rejections;
  - one `session.start` per launch with `session.id`, which is what
    crash-free sessions counts;
  - resource attributes `service.version` = `<version>+<build>` and
    `app.build`, read from `expo-application`;
  - an optional `identify(user)`.

  Fixes then reach users as a dependency bump, not a codemod.

- **Thin owned wiring.** Add a scaffold-once `src/lib/telemetry.ts`, called
  first in `app/_layout.tsx`. It is skipped in Jest and enabled unless the
  endpoint is empty.
- **Trace context.** `buildRuntimeInterceptors` gains (or reuses **[u]**) a
  `traceparent` interceptor, so each RPC from the app links to its server
  span. That is the "fetch spans" equivalent for Connect.
- **Endpoint and key per env.**
  - Dev: Metro's `enhanceMiddleware` (already used for `/__forge/log`) gains an
    `/_otel` relay to the local collector (`OTEL_EXPORTER_OTLP_ENDPOINT`,
    default 127.0.0.1:4318), mirroring `forgeOtelProxy()`. The device sends to
    its Metro origin and nothing secret is involved.
  - Hosted: the build env carries `EXPO_PUBLIC_FORGE_OTEL_ENDPOINT`, which is
    the endpoint+key URL `forge obs client-key` prints (Phase 3 C1 wires it
    from KCL).
  - Off Reliant Cloud: the user's relay URL.
- **Guard.** A Go test asserts that the RN template and the runtime entry never
  read `OTEL_EXPORTER_OTLP_HEADERS` or any ingest-token variable, and that
  nothing named `*TOKEN*` is `EXPO_PUBLIC_*`.

**Later slices.**

- **T3: Hermes source maps.** A `BuildOutput` for the bundle's `.map` is pushed
  like web's `<frontend>-sourcemaps:<build id>`, keyed by `app.build`, and the
  control-plane symbolicator learns it. This is cross-repo: the CP PR ships
  first, per the briefing rule.
- **T4: native (non-JS) crashes.** An Expo config plugin plus a small native
  module reports iOS MetricKit diagnostics (`ClientAppReleaseHealth` already
  counts MetricKit exits **[v]** docstring) and Android `ApplicationExitInfo` on
  next launch.

**Alternatives argued.**

- (A) **Full OpenTelemetry JS SDK** (`sdk-trace-base` + OTLP exporters).
  - For: standard.
  - Against: heavy for Hermes, partial RN support, and it still needs our own
    session/crash semantics. The data contract is OTLP either way, so it stays
    swappable.
- (B) **A vendor SDK** (Sentry/`sentry-expo`).
  - For: mature native crash capture and symbolication.
  - Against: the data leaves forge's pipeline, so `obs check --client` and
    issues tied to releases go blind, and it makes forge choose a vendor for the
    user. It stays a documented path: the user owns it and points it at their
    own vendor.
- (C) **Recommended:** a small forge exporter in the runtime package over
  OTLP/JSON.
  - It is production from day 0 and drops into the existing ClientApp, client
    key and `obs check --client` contract, with no new backend surface.
  - The cost is owning a small exporter. It deliberately mirrors the skill's
    recipe, which already defines the semantics `obs check` needs.

**Semver.** A minor web-runtime release (new entry). New owned templates. No
KCL change: `Frontend.telemetry` stays refused for `rn`
(`kcl/schema.k:6083`), because the mobile app's telemetry declaration is
`forge.ClientApp`.

**Slices.**

| ID  | Content                                                                                                                                            | Size    | Depends |
| --- | -------------------------------------------------------------------------------------------------------------------------------------------------- | ------- | ------- |
| T1  | runtime `/native-telemetry` (errors, fatal, sessions, flush) + owned `telemetry.ts` + `_layout` call + Metro `/_otel` dev relay + token guard test | M       | —       |
| T2  | `traceparent` propagation from app RPCs; a `forge obs` trace shows the app → API span                                                              | S       | T1      |
| T3  | Hermes source-map BuildOutput + push + CP symbolication                                                                                            | M (+CP) | T1, B2  |
| T4  | native crash plugin (MetricKit / ApplicationExitInfo)                                                                                              | M       | T1      |

**Verify.**

- **T1:**
  - Jest for exporter batching, flush, fatal path and session id.
  - Device: `forge env up dev`. Throw from a button on the iOS sim and the
    Android emulator. Confirm the ERROR appears in local ClickStack
    (`forge obs issues dev --platform react-native`) and that a
    `session.start` is counted. Force a fatal, relaunch, and confirm
    `obs check dev --client <app>` counts a crashed session (INCONCLUSIVE
    `low_adoption` is expected at n=1).
  - Bundle check: `npx expo export --platform ios` and assert no `@hyperdx`
    and no DOM telemetry strings in the bundle.
- **T2:** one trace id across the app span and the API span.
- **T3:** symbolicated stack in `obs issues` for a release build.
- **T4:** a native `abort()` reported on next launch.

---

## Phase 3 — Per-env config and shipping (gaps 6 and 4)

### C1. Per-env native build config, declared once in KCL (gap 6)

**Today [v].**

- RN reads build-time `EXPO_PUBLIC_*`:

  - `EXPO_PUBLIC_API_URL` beats the generated `DEV_API_URL`
    (`src/lib/connect.ts.tmpl:13`, `apiurl_gen.ts.tmpl`);
  - `EXPO_PUBLIC_FORGE_HANDOFF_REDIRECT` and `FORGE_UNIVERSAL_LINK`
    (`auth/context.tsx.tmpl:43-44`);
  - `MOCK_API`, `USE_RN_FETCH` and `FORGE_DEVLOG_ORIGIN`.

  Nothing per env sets them for a store build.

- Web gets `runtime_config` resolved per env (`forge.WorkloadURL`,
  `kcl/schema.k:5085-5131`) into `config.js` (`window.__FORGE_CONFIG__`,
  `pkg/deploy/runtimeconfig.go:12-33`). It is written after the build, so one
  release is promoted by digest across envs.

**Design.**

- An `rn` Frontend's per-env values are declared in KCL with the primitives that
  already exist: `env_vars` with `forge.EnvVar{frontend_url|…}`, and a
  `WorkloadURL` for the API.
- Forge resolves them at **build** time into the `EXPO_PUBLIC_*` environment of:
  - the dev Metro process (`forge env up`);
  - the app's `ShellBuild` (B2).
- forge derives these keys when they are unset, the same "derive only if unset"
  rule as `_handoff_env`:
  - `EXPO_PUBLIC_API_URL` (API WorkloadURL);
  - `EXPO_PUBLIC_FORGE_UNIVERSAL_LINK` and the handoff redirect (from the
    ClientApp);
  - `EXPO_PUBLIC_FORGE_OTEL_ENDPOINT` (Reliant Cloud: from the client-key
    endpoint; else from a declared relay).

**Why not runtime config.**

- (A) **Runtime document fetched at launch.** Serve a JSON twin of `config.js`
  from the site or the broker, so a binary is promoted across envs like web.
  Rejected as the default:
  - it is a chicken-and-egg problem (the app needs a URL to fetch its URL);
  - store binaries are per env anyway (different signing, store tracks, and a
    ClientApp per env, `kcl/schema.k:9811` "This declaration is per env");
  - it adds a launch-time network dependency and an offline failure mode.
- (B) **expo-updates channels per env.** That is the user's tool for "change
  without a store rebuild". forge records it (B3) and does not replace it.
- (C) **Recommended:** declared per env, resolved at build. It is declarative,
  has one source of truth with web (`WorkloadURL`), and invents no mode.
- A JSON runtime document (A) stays an additive option for values that must
  change without a release (feature flags, a maintenance banner). It is
  deferred to an open question.

**Semver.**

- Additive: forge only derives keys the author left unset.
- **[u]** Confirm whether `frontendBuildEnv` (`internal/cli/deploy.go:3232`) or
  `forge env up` already passes `env_vars` for `type = "rn"`. If not, applying
  declared `env_vars` to rn frontends is new behaviour on an existing field.
  It is benign, because they were declared to be used.

**Size and verify.**

- Size **M**.
- KCL render fixtures per env.
- Device: point the staging ClientApp at a staging API and confirm the app calls
  it with no hand-set env.

### B1–B3. forge orchestrates EAS/Xcode/Gradle; it never replaces them (gap 4)

**What web gets [v].**

- `forge env deploy` builds the frontend (`buildFrontend`,
  `internal/cli/build.go:2783`).
- Static trees are staged at `<bucket>/releases/<digest>/`, and promotion
  re-points `live/` (`internal/deploytarget/staticsite.go:28-45`).
- Hosted bundles are OCI by digest (`pkg/hostedbundle`).
- Every deploy is a release judged by `obs check`.

**What already exists for mobile [v].**

- `forge.platforms.testflight.Upload` (`xcrun altool --upload-package
$FORGE_ARTIFACT_FILE …`, `kcl/platforms/testflight.k`).
- `forge.platforms.googleplay.Upload` (`fastlane supply --aab=…`,
  `kcl/platforms/googleplay.k`).
- `forge.ShellBuild` + `forge.BuildOutput{path, version_cmd, uri_cmd,
sbom_from}` (`kcl/schema.k:3895-3985`): forge hashes the `.ipa`/`.aab`,
  records it in the release and uploads exactly those bytes.
- `forge release record` (`internal/cli/release_record.go`) for version-only
  records (EAS Update: `ver+build.updateid`).
- There is no `eas.json`, `expo-updates` or `runtimeVersion` anywhere in
  templates or code (rg).

**Design.**

- **B1 — owned build config and a version contract.**
  - The RN scaffold writes an owned `eas.json` with build profiles named after
    the project's envs, each `"distribution": "store"`.
  - Each profile sets `"env"` only for what C1 does not inject.
  - The version of record is `<expo.version>+<ios.buildNumber |
android.versionCode>`, read by `version_cmd = ["npx", "expo", "config",
"--json", "--type", "public"]` through a tiny owned script. That is Expo's
    own tool, so forge does not parse `app.json` itself.
  - The **same string** is what `native-telemetry` stamps as
    `service.version`. One forge test asserts the two derivations agree,
    because `obs check --client` joins on it.
- **B2 — the app as a workload.**
  - `forge scaffold frontend --kind rn` (or a flag on it **[u]** naming TBD)
    writes, per env, a `tool` workload for each platform. Its
    `build = forge.ShellBuild{cwd = "frontends/<app>", cmd = "eas build
--local --non-interactive --platform ios --profile <env> --output
build/<app>.ipa", outputs = [forge.BuildOutput{path, version_cmd,
sbom_from}]}` is bound to `forge.platforms.testflight.Upload` /
    `googleplay.Upload`.
  - It is written commented out or in non-dev envs only, so `env up dev` never
    runs a store build.
  - `forge env deploy <env>` then builds with the user's EAS/Xcode/Gradle,
    records the bytes and uploads them.
  - Afterwards: `forge obs check <env> --client <app> --build N --wait`.
- **B3 — OTA.** The skill and a documented `ShellBuild`-less step:
  `eas update --channel <env>` followed by
  `forge release record --env <env> --version "<ver>+<build>.<updateid>"`.
  `obs check` already orders OTA builds between store builds **[v]** (r3 §2).

**Alternatives argued.**

- (A) **A `forge mobile build|submit` verb wrapping EAS.**
  - Rejected: it stands in for EAS, adds a permanent public surface (verb,
    flags, exit codes, `--json`), and duplicates `ShellBuild`/presets that
    already record and upload bytes.
- (B) **EAS cloud builds + `eas submit`.**
  - Allowed, but not the default. forge can only record bytes it holds. A
    cloud build is wired as `cmd = "eas build --wait --json … && ./scripts/fetch-artifact.sh"`,
    which downloads into the `BuildOutput` path.
  - `eas submit` can replace the upload preset with an `OnExternal` deploy
    command. The choice of upload tool stays the user's.
- (C) **Recommended:** `eas build --local` in a `ShellBuild` and the existing
  upload presets. The bytes are local and hashed, the release names exactly what
  shipped, and nothing new enters the public surface beyond scaffold output.

**Open design point (resolve in B2's design note).**

- The `adopt/mobile-app` skill advises **one env per platform**: an env has one
  current release, and iOS and Android ship different builds on different days.
- B2 needs one of two shapes:
  - follow that (envs such as `ios-prod`, `android-prod`, each with its own
    ClientApp); or
  - keep platform workloads in one env, if `forge env deploy` can release one
    workload alone **[u]**.
- Default to the documented convention unless per-workload release exists.

**Semver.** New scaffold output and owned files, plus possibly one additive
scaffold flag (golden `internal/cli/testdata/command_surface.txt` updated). No
new verb, and no change to presets or `release record`.

**Slices and size.**

- B1 **S**: `eas.json`, the version script and the agreement test.
- B2 **M**: scaffold, KCL, skill updates (`adopt/mobile-app` "Rung 2", `deploy/external`).
- B3 **S**: skill plus an example; no code if `release record` suffices.

**Dependencies.** C1 → B2 (a store build needs the per-env API URL). B1 → B2.
B2 → T3.

**Verify.**

- KCL fixtures render the workload and preset per env.
- `forge env deploy <env> --plan-only` shows the build and upload.
- Machine check with real tools, macOS with Xcode:
  - `forge env deploy staging-ios` runs `eas build --local`;
  - the release ledger lists the `.ipa` sha256 and version;
  - the upload is pointed at a TestFlight sandbox app, or stubbed with
    `--plan-only` if no Apple account is available. Report which.
- Android: the same with an `.aab` against Play's internal track.
- Device: install the built `.ipa`/`.apk` on the sim/emulator. Confirm the app
  talks to the env's API, and that its telemetry carries `service.version` equal
  to the recorded version.

---

## Phase 4 — Native component set (gap 3)

**Web [v].**

- 56 Tailwind v4 components in `pkg/components/components/ui`, copied per
  frontend (`installCoreComponents`, `internal/generator/frontend_gen.go:563`).
- Tested by type-contract, lint/a11y and visual tests (`pkg/components/library_*_test.go`).
- CRUD pages import alert_banner, button, filter_bar, input, key_value_list,
  label, modal, page_header, select, skeleton_loader and textarea, plus
  shared-web entity-name, entity-picker and status-badge.

**Native [v].**

- 10 primitives (`pkg/components/native/library.go:41-52`) with hand-copied hex
  tokens (`tokens.ts:9-12`).
- Copied into `packages/ui-native` **only in the workspaces layout**
  (`internal/generator/frontend_workspaces.go:894-918`). A non-workspace RN app
  uses raw `react-native` (`app/index.tsx.tmpl:33`).
- The tests are Go embed tests only.
- The `ui-native-package` skill says "It is not a design system" and lists
  DataTable, FilterBar, Modal and others as **not ported**.

**Design.**

- **N1 — one install path and a test harness (refactor first).**
  - Copy the native library into a non-workspace app too (`src/components/ui/`),
    through the same function that writes `packages/ui-native`, so generated
    screens have one import surface in both layouts.
  - Add a Jest + `@testing-library/react-native` render test per primitive,
    plus a type-contract test like web's.
  - Add a **token drift test**: native `tokens.ts` values equal the web
    `@theme` values in the shipped CSS templates. This uses one table in
    `pkg/components` as the oracle. A test is chosen over generating both
    files because generating them would change two owned web templates and need
    codemods for no user gain.
- **N2 — the CRUD minimum set.** It needs no new native dependencies; every
  component is RN core + safe-area:

  - AlertBanner;
  - Textarea (Input `multiline`);
  - Select (RN `Modal` + `FlatList` sheet);
  - EnumSelect;
  - EntityPicker (searchable sheet over the referent's List hook);
  - EntityName;
  - StatusBadge / Badge;
  - KeyValueList;
  - SkeletonLoader;
  - EmptyState;
  - SearchInput / FilterBar;
  - ListRow;
  - ConfirmationDialog;
  - Toast host (subscribes to the shared `emitToast` bus).

  Each gets accessibility props (role, label, hitSlop ≥ 44pt) asserted in its
  test. Date and time fields use an ISO text input first. A platform picker
  (`@react-native-community/datetimepicker`, in the Expo matrix **[u]**) is an
  opt-in follow-up.

- **N3 — rewrite the `ui-native-package` skill.** It becomes "the primitives
  plus the CRUD set; FlatList, not DataTable; Tabs/Drawer are expo-router's;
  outgrow to Tamagui/Unistyles/NativeWind when you need a design system".

**Alternatives argued.**

- (A) **Grow forge's own primitives (recommended).**
  - No dependencies, copy-in and owned like web. forge keeps withholding a
    visual identity, and nothing churns per SDK.
- (B) **NativeWind (+ react-native-reusables, shadcn-style copy-in).**
  - For: the same `className` idiom as web, and tokens shared through Tailwind.
  - Against: Babel/Metro integration that breaks across SDK bumps (the pinned
    Expo matrix makes this a recurring cost), and it imposes a styling system
    on every app.
- (C) **Tamagui/Unistyles.**
  - A real design system, but a mode decision forge should not make for the
    user. The skill keeps pointing at it as the outgrow path.

**Semver.**

- `pkg/components/native` is Go `pkg/`, a public surface. Only additions are
  made: new registry entries, and `Primitives()` keeps its contents.
- The copied components are owned. New ones are written if missing, so adding
  them to existing projects is opt-in through `forge project rescaffold` or
  `forge component add` **[u]** (confirm a native add path exists; otherwise
  N1 adds it to the existing component verb).

**Slices.**

- N1 **M**.
- N2 **L** (~14 components with tests), splittable in two PRs:
  - inputs (Select, EnumSelect, EntityPicker, Textarea);
  - display (the rest).
- N3 **S**.

**Verify.**

- Jest render and a11y tests per component.
- `task test -- ./pkg/components/...`.
- Device: a dev-only `app/__forge/components.tsx` gallery (`__DEV__`-guarded,
  so it is dropped from production bundles, the same precedent as devlog,
  `_layout.tsx.tmpl:12-17`). Check it on the iOS sim and the Android emulator
  in light and dark mode, with the largest dynamic-type setting and with
  VoiceOver/TalkBack focus order.

---

## Phase 5 — Generated CRUD screens and nav (gap 1)

**Web [v].**

- `generateFrontendPages` (`internal/cli/generate_frontend_pages.go:99`) takes
  the proto CRUD entities (`codegen.ExtractCRUDEntities` filtered by real entity
  definitions, FK referents, and the `routes` allowlist).
- It is gated to `nextjs`/`vite-spa` (`:130-133`) and switched by
  `pageLayoutForKind` (`~:536-596`). The templates are
  `internal/templates/frontend/pages/*.tmpl` and `vite-spa-pages/*.tmpl`.
- Pages are **scaffold-once**.
- Nav is `generateFrontendNav` (`generate_frontend_nav.go:45`). It writes
  Tier-1 per-entity `src/lib/nav-routes/<slug>_gen.ts` and
  `dashboard-tiles/<slug>_gen.tsx`, gathered by `import.meta.webpackContext` /
  `import.meta.glob`.
- RN gets generated hooks already (`isHookFrontendType`,
  `generate_frontend_hooks.go:326`) but only `apiurl_gen.ts` from nav
  (`generateReactNativeFrontend`, `:438-461`, "RN scaffolds carry no
  nav/dashboard/runtime").

**Design.**

- **R1 — refactor first: static registries and a per-kind page layout.**
  - Nav (and mocks, K1) registries become a generated **static barrel**
    (`nav-routes/index_gen.ts` importing each `<slug>_gen.ts`). The generator
    already knows the entity set, so no bundler glob is needed.
  - Metro has no `import.meta.glob`. `require.context` exists in Expo's Metro
    because expo-router uses it **[u]**, but it is a bundler-specific
    experimental feature.
  - Recommendation: static barrels for **all** kinds. The web Tier-1 registry
    files keep their export shape, so the owned `nav.tsx`/`dashboard.tsx` are
    untouched, and one mechanism replaces three.
  - Alternative: static barrels for RN only. That is less churn, but keeps two
    mechanisms.
  - Also turn `pageLayout` into the one per-kind table (templates + path funcs
    - component import base), and route the scattered kind checks listed in r1
      §2 through `config` frontend-kind helpers where touched. Do not rewrite the
      rest.
- **R2 — list and detail screens.**
  - Templates in a new `internal/templates/frontend/react-native-pages/`:
    - `app/(app)/<slug>/index.tsx`: FlatList over the List hook, pull to
      refresh, infinite scroll on `page_token`, SearchInput, StatusBadge,
      EntityName;
    - `app/(app)/<slug>/view.tsx?id=…`: KeyValueList, Edit and Delete with a
      ConfirmationDialog.
  - **Route shape `view?id=`**, not `[id]`:
    - the scaffold's `build` script is an Expo web static export
      (v1.35.0 migration skill), and `[id]` needs `generateStaticParams`
      there, exactly the Next.js trap;
    - query-id routes are also what Next uses
      (`src/lib/entity-routes.ts`), so a universal link can deep-link the same
      path on web and mobile;
    - move `entity-routes.ts` into `shared/` so both kinds import it.
  - Alternative: `[id]`, which is native-idiomatic. Rejected for those reasons.
- **R3 — create and edit screens.**
  - Forms from the entity's fields with the native Input, Textarea, Switch,
    Select, EnumSelect and EntityPicker.
  - Validation reuses the zod schema dialect the web pages use (frontend
    package.json `forge` block, `generate_frontend_pages.go:161`).
  - Evaluate reusing `mocks/entity-descriptor.ts.tmpl` as a platform-neutral
    field model in `shared/` rather than duplicating field logic in two template
    sets (refactor-first; decide in R1).
  - Read-only and computed fields render read-only, matching the web
    templates' masks (`frontend_pages_mask_test.go`).
- **R4 — nav and home.**
  - The owned `app/(app)/_layout.tsx` is a Stack with a "Browse" home that lists
    the registry's entities. It uses no new native dependencies: Tabs and Drawer
    pull in gesture-handler/reanimated, and choosing them is the user's starter
    rewrite.
  - Sign-in (`app/sign-in`) and the callback stay outside the `(app)` group's
    AuthGate.

**Existing apps.**

- Pages are scaffold-once, so births in an existing RN app would add routes
  unasked on the next `forge generate`. They could also collide with the user's
  own `app/` tree.
- **New** RN frontends get pages by default.
- **Existing** ones get none until they opt in: set `routes` in the frontend's
  package.json `forge` block or KCL `Frontend.routes`. This reuses the existing
  allowlist primitive (`routeFilterFor`, `:148`) with an absent-means-none
  default for RN frontends born before the feature. Read the birth ledger in
  `.forge/scaffolded/`; do not invent a new flag.
- The generator also refuses to write into a route path a user file already
  claims, and reports it the way `reportStaleFrontendRouteDirs` does.

**Semver.**

- Additive templates and generation.
- The existing-app default keeps today's behaviour.
- `routes` semantics are unchanged for web.

**Slices.**

| ID  | Content                                                                              | Size | Depends          |
| --- | ------------------------------------------------------------------------------------ | ---- | ---------------- |
| R1  | static registry barrels (all kinds), per-kind `pageLayout`, `entity-routes` → shared | M    | —                |
| R2  | RN list + detail templates, gate lifted for `react-native`                           | M    | R1, N2 (display) |
| R3  | RN create + edit, field model, zod                                                   | L    | R2, N2 (inputs)  |
| R4  | `(app)` group, Browse home, nav registry consumption                                 | S    | R1, R2           |

**Verify.**

- Mirror the web tests for RN: `generate_frontend_pages_test.go`,
  `_routes_test.go`, `_fk_test.go`, `_fields_test.go`,
  `frontend_pages_mask_test.go`, `frontend_pages_guards_test.go` and
  `page_scaffold_prettier_test.go`.
- Plus an RN `tsc --noEmit` and `expo export --platform ios,android` over a
  generated multi-entity fixture project, run in `task test` (gated with
  `testkit.Slow`).
- Device: on a scaffolded project with two entities and an FK, on the iOS sim
  and the Android emulator, run list → detail → edit → save → back.
  Then create with the FK picker, delete with confirm, pull to refresh, and
  infinite scroll past one page (with seeded data, `forge db seed apply`).
  Also open a universal link to `view?id=` from cold start.

---

## Phase 6 — Mock data and scenarios (gap 2)

**Web [v].**

- `EmitFrontendMockSurface` (`internal/generator/frontend_mocks.go`) writes
  `src/mocks/<entity>_gen.ts`, scenarios and the Connect mock transport
  (`src/lib/mock-transport_gen.ts`, no MSW), gathered by bundler globs.
- Production exclusion is an env flag plus a literal dynamic `import()`, so the
  bundler makes a lazy chunk (`vite-spa/src/lib/connect.ts.tmpl:105-166`,
  `nextjs/.../connect.ts.tmpl:109-185`).
- The per-env runtime `fixtures` field is web-only (`kcl/schema.k:6068`).
- RN is excluded by `frontendKindHasMockSurface` (`frontend_gen.go:73-79`).
  The reason given is that its `connect.ts` never references the mock
  transport and Metro would bundle the fixtures.

**Design (K1).**

- The mock surface's registries become static barrels (R1).
- RN `connect.ts` gains a mock branch,
  `if (process.env.EXPO_PUBLIC_MOCK_API === "true" || … "hybrid") { const { createMockTransport } = require("./mock-transport_gen"); … }`.
  `babel-preset-expo` inlines `EXPO_PUBLIC_*` at build and the minifier drops
  the dead branch **[u]: verify with an export**. This is the same pattern as
  the `__DEV__` devlog require.
- **Belt and braces:** the Metro `resolveRequest` (already customised) maps
  `mock-transport_gen` and `src/mocks/**` to `{type: "empty"}` whenever
  `NODE_ENV === "production"` and the flag is off. Fixtures cannot ship even if
  a user imports them elsewhere.
- **The guard that matters:** a forge test exports a production bundle of the
  template app with mocks off and asserts that no fixture marker string appears
  in it. It exports again with mocks on and asserts that the marker is present.
- **K2 — scenarios on device.**
  - `EXPO_PUBLIC_FIXTURES_SCENARIO` picks a scenario at build.
  - A `__DEV__`-only `app/__forge/scenarios.tsx` switches scenarios live in dev
    builds (it resets the query cache).
  - The KCL `fixtures` check stays web-only: a store binary has no runtime
    config document. Relaxing it would be additive later if C1's deferred
    runtime document ever lands.

**Alternatives argued.**

- (A) **Platform extensions** (`mock-transport.native.ts` stub).
  - Does not separate dev from prod, so it is rejected.
- (B) **A separate dev entry point/app variant.**
  - Doubles the app config and fights expo-router's single entry.
- (C) **Recommended:** build-time flag + DCE + an empty-module resolver guard +
  a bundle-absence test.

**Semver.**

- Additive.
- `FrontendTypeHasMockSurface` is internal, so widening it is free.
- `connect.ts` is owned, so existing apps get the branch through
  `forge project rescaffold`, and the playbook explains it. This is a new
  feature, not a fix, so no codemod.

**Slices.**

- K1 **M** (depends on R1).
- K2 **S** (depends on K1).

**Verify.**

- The bundle-absence test above.
- `generate_frontend_mocks_test.go` RN cases.
- Device: `EXPO_PUBLIC_MOCK_API=true forge env up dev` with no backend. The
  CRUD screens (R2) render default-scenario data on both simulators, and
  switching to an "empty" scenario shows EmptyState.

---

## Dependency graph and critical path

```
P0a ─┐
P0b ─┼─> stack marked ready (with the device acceptance run)
M1 ──┘
T1 ─> T2
T1 ─> T4
C1 ─> B2 ─> T3 (+ control-plane PR)
B1 ─> B2
N1 ─> N2 ─┬─> R2 ─> R3
R1 ───────┼─> R2 ─> R4
R1 ─> K1 ─> K2
```

- **Can run in parallel after Phase 0:** T1, C1, B1, N1 and R1 touch disjoint
  areas.
- **Critical path to full parity:** N1 → N2 → R2 → R3 (the largest chain,
  ~L+L).
- **Critical path to "shippable and observable":** C1 → B2 (+B1), with T1 in
  parallel.

## Testing tiers (per repo rules)

- **Every slice:**
  - `task test:short -- ./internal/<pkg>/...` while iterating;
  - `task test -- ./internal/<pkg>/...` before committing;
  - `forge lint --scope …`.
- **Once at the end:** the full gate plus `task test:e2e` in the background.
- Slow template-app tests (`expo export`, `tsc`) call `testkit.Slow`.
- **Device checks:** iOS sim and Android emulator per the briefing's
  procedure (Xcode-beta `DEVELOPER_DIR`, AVD `forge-mobile`, `TMPDIR` set).
  Proposal: capture each device check as a Maestro flow in testdata so it can be
  repeated by hand now and by a macOS runner later (open question).

## Recovery (roll forward)

- No schema migrations are involved.
- KCL meaning changes are limited to P0a, which restores main's meaning. If it
  shipped wrong, the fix-forward is a render fix plus a main-compat fixture.
- Codemods are idempotent and leave edited files alone (Next notes), so a bad
  codemod is fixed by a corrected codemod in the next patch release. Files it
  already rewrote match the new template, which the next fix can match exactly.
- The runtime package carries the telemetry logic, so a telemetry defect is
  fixed with a patch release of `@reliantlabs/forge-web-runtime`.

## Open questions

Questions 1, 2, 3 (env shape) and 6 are answered in "Decisions" at the top.

3. B2: is there an Apple/Play sandbox account for a real upload check?
4. C1: is a JSON runtime document (feature flags without a store release) wanted
   at all, or is that expo-updates' job?
5. R1: unify registries to static barrels for web too (recommended), or RN-only?
6. Is there a macOS CI runner for Maestro device flows, or do device checks
   stay manual acceptance?
7. T3/T4 need control-plane work (symbolicator for Hermes maps, MetricKit and
   exit-info ingestion). Which team owns it and when?
