---
name: frontend-workspaces
description: Opt-in pnpm-workspaces layout for sharing TypeScript code across multiple frontends (web + mobile). When to use it, the resulting layout, how to add new shared packages, and the dev loop.
---

# Frontend Workspaces

## When to use this

The default forge layout gives each frontend its own standalone
`package.json` under `frontends/<name>/`. That works fine for a single
frontend — but the moment you add a second one (e.g. a Next.js web app
plus a React Native Expo app), each frontend ends up with:

- Its own copy of the buf-generated Connect TS clients (`src/gen/`).
- Its own copy of the React Query hook wrappers.
- No clean way to share custom hooks, design tokens, or domain types.

The pnpm-workspaces layout reshapes the project into a pnpm workspace
so all frontends can share these pieces from one source of truth.

Reach for it when:

- You have **two or more frontends** (web + mobile is the canonical
  case).
- You want **one place** for the generated TS clients, hooks, and the
  logic every app needs (formatting, events, query behaviour).
- You're OK adopting **pnpm** as the package manager (pnpm is required
  — it's the only manager that handles `workspace:*` resolution
  cleanly).

If you only have one frontend, leave the layout off. The default layout
is simpler.

## Turning it on

Pass `--frontend-workspaces` to `forge project new`. That writes
`pnpm-workspace.yaml` at the project root, and **that file is the switch**:
forge detects the layout from it, so there is no `frontend:` block in
`forge.yaml` to set. To adopt the layout in an existing project, add the root
`pnpm-workspace.yaml` (`packages: ["packages/*", "frontends/*"]`); the next
`forge generate` emits `packages/api` and `packages/hooks` without disturbing
your existing frontend's code. `packages/core` arrives with the next
`forge scaffold frontend`, or as below. Delete the file to go back to the
per-frontend layout.

## Resulting layout

```
<project root>/
  pnpm-workspace.yaml          # lists packages/* + frontends/*
  packages/
    api/                       # @<project>/api
      package.json
      buf.gen.yaml             # buf emits TS stubs here
      src/
        index.ts               # re-export barrel
        gen/                   # buf-generated *_pb.ts (committed, like all generated code)
    hooks/                     # @<project>/hooks
      package.json
      src/
        transport.ts           # setApiTransport() bootstrap
        use-api-query.ts       # base wrappers (DOM-free)
        use-api-mutation.ts
        index.ts
        generated/             # per-service hooks (forge-generated)
          users-hooks_gen.ts
          orders-hooks_gen.ts
          index.ts
    core/                      # @<project>/core — DOM-free logic every app shares
      package.json             # one export per module, no barrel
      portable-globals.d.ts    # the globals shared code may use
      src/
        format.ts              # formatters, createStatusVariants()
        query-key.ts           # bigint-safe query-key hashing
        query-policy.ts        # retry and mutation-toast policy
        event-bus.ts           # EventBus<Events>
        event-hooks.ts         # createEventHooks()
    ui-web/                    # @<project>/ui-web — shared web components
      package.json
      src/
        components/
          ui/                  # React/Tailwind component library
            button.tsx
            card.tsx
            ...
        index.ts               # re-export barrel
  frontends/
    web/                       # Next.js
      package.json             # declares "@<project>/api": "workspace:*"
                               # "@<project>/core" and "@<project>/ui-web" too
      tsconfig.json            # paths: "@/components/ui/*" → ui-web
      src/
        lib/connect.ts         # builds Transport, calls setApiTransport()
        ...
    mobile/                    # Expo / React Native
      package.json             # api, hooks, core; NOT ui-web (web-only)
      ...
```

The npm scope is derived from your project name (`forge.yaml: name`).
`name: my-app` produces `@my-app/api` and `@my-app/hooks`. The scope is
lowercased and stripped to valid npm chars; falls back to `@app` if the
name doesn't produce a valid segment.

## Dev loop

After flipping the flag and running `forge generate`:

```bash
# install + link all workspace members in one shot
pnpm install

# run a frontend
pnpm --filter web dev      # Next.js
pnpm --filter mobile start # Expo

# type-check everything (each workspace + each frontend)
pnpm -r typecheck
```

### Building a Next.js image

Generate and commit the root `pnpm-lock.yaml` with `pnpm install` before
building. A new workspace Next.js Dockerfile uses the project root as its
context, so shared packages and the root lock are available:

```bash
docker build -f frontends/web/Dockerfile .
```

The generated GitHub CI image step uses that same root context. Forge's
normal frontend build runs the package manager directly; it does not use this
Dockerfile. A separately declared `forge.DockerBuild` must use context `.` and
name `frontends/web/Dockerfile` explicitly. Docker reads the adjacent
`Dockerfile.dockerignore` in preference to the root `.dockerignore`; review it
when adding sensitive files. Existing owned Dockerfiles and CI remain yours.
`output: server` retains workspace dependencies in the image; standalone output
is a smaller traced runtime.

## One copy of React and React Query

pnpm links each `packages/*` member against its own copies of what it
depends on. When another member needs a different React than your Next.js app
(an Expo app pins one exactly), `packages/hooks` ends up with a second
`@tanstack/react-query`, and a hook from it reads a context your app's
`<QueryClientProvider>` never wrote: `No QueryClient set`, although the
project typechecks.

A workspace `next.config.ts` therefore resolves React, React Query and the
web runtime's other peers from the app when `packages/*` imports them (the
`sharedPackages` block in its `webpack` function). Vite and Vitest do the same
through `resolve.dedupe`. Keep the block if you edit the config, and add a
library to `singletons` when a shared package hands one of its objects to the
app. `forge project upgrade` adds the block to an unedited webpack function
and names the file otherwise.

## How the pieces fit together

`packages/hooks` and `packages/core` run in Next.js, Vite and React Native.
Their `tsconfig.json` loads no browser lib (`lib: ["ES2022"]`, `types: []`):
`portable-globals.d.ts` declares the runtime globals they may use (`fetch`,
`AbortSignal`, `URL`, timers and a few more). So `window`, `document`,
`location` or `indexedDB` fails `pnpm run typecheck` and `forge lint`, even
though every app would bundle it. Keep such code in the app, or pass what it
needs in as an argument.

- Add a declaration to `portable-globals.d.ts` only for something the browser,
  React Native and Node all have.
- `portable-guard.ts` fails the typecheck if a dependency's types bring the DOM
  back. `forge lint` typechecks the packages whose `tsconfig.json` includes it.
- A global that exists but behaves differently per runtime still passes. Test
  shared code on each target.

Because the hooks package can't construct its own fetch-based
Transport (that's frontend-specific), it exposes a tiny `transport.ts`
shim:

```typescript
// packages/hooks/src/transport.ts
import { createClient, type Transport } from "@connectrpc/connect";

let _transport: Transport | null = null;

export function setApiTransport(t: Transport) { _transport = t; }
export function connectClient<S>(service: S) {
  return createClient(service, _transport ?? throwIfNull());
}
```

Each frontend builds its Transport (browser fetch in Next.js, custom
fetch in React Native) once at startup and hands it over:

```typescript
// frontends/web/src/lib/connect.ts (auto-generated)
import { setApiTransport } from "@my-app/hooks";

export const transport = buildTransport();
setApiTransport(transport);
```

After that, every hook in `@my-app/hooks/generated` resolves its
Connect client against whichever Transport is registered. The hook
files themselves don't import from frontend-specific paths, so they
work identically in every workspace member.

## The `core` package

`packages/core` holds pure functions and factories. Whatever has state is
created by each app, so two apps never share an instance or a type:

| In `packages/core` | In each app's `src/lib` |
| ------------------ | ----------------------- |
| `formatValue` and the other formatters, `createStatusVariants()` | the status registry (`format-utils.ts`) |
| `EventBus<Events>` | `EventMap`, the `EventBus` subclass and its instance (`events.ts`) |
| `createEventHooks()` | the React context and the `useEvent` hooks (`use-event.ts`) |
| query-key hashing, `createQueryPolicy()` | the `QueryClient` and `mutationMeta` (`query-client.ts`) |

Apps keep importing `@/lib/…`: those files are thin facades over core. Each app
still merges its own events with `declare module "@/lib/events"`.

core imports no library at run time: React, Connect and web-runtime functions
are passed into its factories, so it cannot add a second copy of one to a
bundle. Keep it that way, and import by subpath
(`@<scope>/core/format`); there is no barrel.

### Adding core to an existing workspace project

`forge generate` never writes `packages/core`: a new workspace member that
`pnpm-lock.yaml` does not record fails `pnpm install --frozen-lockfile`.
`forge scaffold frontend` adds it (the new app uses it; run `pnpm install`).
To adopt it in apps you already have:

1. List what is on offer. `--all` matters: the report shows only the first
   few files of each group.

   ```bash
   forge project upgrade --check --all
   ```

2. Take every `packages/core/…` file it lists as absent. If your
   `packages/hooks` predates the DOM-free typecheck, take its three files in
   the same command. Paths go after one `--force`:

   ```bash
   forge project upgrade --force packages/core/package.json packages/core/tsconfig.json # … and the rest

   forge project upgrade --force packages/hooks/tsconfig.json \
     packages/hooks/portable-globals.d.ts packages/hooks/portable-guard.ts
   ```

   `packages/hooks/tsconfig.json` is listed as carrying lines of its own even
   if you never edited it, because it is an older forge template. The new one
   needs both `portable-*` files: without them the typecheck fails with
   `File '…/portable-globals.d.ts' not found`.

   This run ends by saying `packages/core`'s typecheck did not run: it has no
   `node_modules` until the next step.

3. Add `"@<scope>/core": "workspace:*"` to each app's `dependencies`, then run
   `pnpm install` at the root and commit the lockfile.
4. Run `forge project upgrade --check --all` again: each app's `src/lib` files
   now compare against the facades (`events.ts`, `use-event.ts`,
   `format-utils.ts`, `query-client.ts`). An unedited one is listed as
   carrying lines of its own too, so use `git log -- <file>` to tell whether
   you changed it. `--force` the ones you did not, and merge the others by
   hand. Files you do not force are never changed.

A `packages/core` of your own under another name is left alone, and new apps
then keep their own copies under `src/lib`.

## The `ui-web` package

`packages/ui-web/` holds the shared React + Tailwind component library
that browser-targeted frontends (Next.js, Vite SPA) import from. In the
non-workspaces layout the same components get copied into EVERY
`frontends/<name>/src/components/ui/` directory. With workspaces on
they live ONCE under `packages/ui-web/src/components/ui/`, and per-
frontend tsconfig path mapping redirects the existing
`@/components/ui/*` imports to the shared package.

The mapping is scoped to `/ui/` deliberately — non-ui local paths
like the owned `@/components/nav.tsx` and `@/components/session_nav.tsx`
keep resolving against the per-frontend `src/` tree, so the components
each frontend owns keep working unchanged.

One package serves every web frontend, so it carries the sign-in
component (`login_form`) unless no web frontend in the workspace signs
in (each was scaffolded `--auth-mode none`, with no
`src/lib/auth/native-login.ts`). Adding one that does brings it in.

### Ownership rule

forge writes `packages/ui-web/` files **once**, on first scaffold.
After that re-running `forge generate` is a no-op for every file under
the package — the user owns them. Edit, restyle, delete, rename
freely; nothing here will be clobbered.

`src/index.ts` (the re-export barrel) is seeded once from the
components directory and then owned by you too. Add or remove
`export { default as ... }` lines as you grow the library — forge
won't fight you.

### How frontends import from it

Templates keep their existing `@/components/ui/...` import sites
unchanged — no rewrite required when flipping workspaces on. The
redirection happens at the tsconfig + bundler level:

```jsonc
// frontends/web/tsconfig.json (workspaces mode)
"paths": {
  "@/components/ui/*": ["../../packages/ui-web/src/components/ui/*"],
  "@/*": ["./src/*"]
}
```

For Vite frontends the same alias is mirrored in `vite.config.ts` so
the bundler resolves to the same paths the type-checker sees.

Next.js reads `tsconfig.json` paths directly through its webpack
config — no extra wiring needed.

### Adding a new component

```bash
# 1. write the component file:
$EDITOR packages/ui-web/src/components/ui/my_widget.tsx

# 2. expose it from the barrel:
$EDITOR packages/ui-web/src/index.ts
#   add: export { default as MyWidget } from "./components/ui/my_widget";
```

Then in a frontend:

```typescript
import MyWidget from "@/components/ui/my_widget";    // path-mapped, default
// or
import { MyWidget } from "@<scope>/ui-web";          // named barrel export
```

### React Native does NOT consume `ui-web`

`packages/ui-web/` is web-targeted (DOM lib enabled, Tailwind
utility classes). React Native frontends use platform-specific
primitives and don't depend on the package. The forge generator
skips the workspace dep when scaffolding RN frontends.

### Why this isn't on npm

`packages/ui-web/` is project-specific scaffolding, not a shared
library. forge seeds a starting set (button, card, data table, etc.)
and gets out of the way — components are yours to fork, restyle, or
rewrite to match your product. Publishing to npm would defeat the
point of giving every project its own forkable design system.

## Adding a new shared package

You can add your own shared packages alongside the forge-generated
`packages/api/`, `packages/hooks/`, `packages/core/` and `packages/ui-web/`. Common
examples:

- `packages/types/` — shared TypeScript types not derived from protos.
- `packages/utils/` — shared helpers.
- `packages/ui-mobile/` — if you want a React Native primitives layer
  paralleling `ui-web`.

```bash
mkdir packages/ui
cd packages/ui
pnpm init
# edit package.json:
#   "name": "@my-app/ui"
#   "main": "./src/index.ts"
```

Then in a frontend:

```bash
cd frontends/web
pnpm add @my-app/ui   # resolves to workspace:*
```

Forge will never touch your own packages.

## What forge owns vs you

| Path | Owner | Regenerated by `forge generate`? |
| ---- | ----- | -------------------------------- |
| `pnpm-workspace.yaml` | forge (initial), you (after) | only if missing |
| `packages/api/package.json` | forge (initial), you (after) | only if missing |
| `packages/api/src/index.ts` | you | only if missing |
| `packages/api/src/gen/` | forge | every run (buf) |
| `packages/hooks/package.json` | forge (initial), you (after) | only if missing |
| `packages/hooks/src/use-api-*.ts` | forge (initial), you (after) | only if missing |
| `packages/hooks/tsconfig.json`, `portable-*` | forge (initial), you (after) | only with a new `tsconfig.json` |
| `packages/hooks/src/generated/` | forge | every run |
| `packages/core/` | forge (initial), you (after) | never; `forge scaffold frontend` writes what is missing |
| `packages/ui-web/package.json` | forge (initial), you (after) | only if missing |
| `packages/ui-web/tsconfig.json` | forge (initial), you (after) | only if missing |
| `packages/ui-web/src/components/ui/*.tsx` | forge (initial), you (after) | only if missing |
| `packages/ui-web/src/index.ts` | forge (initial), you (after) | only if missing |
| `frontends/<name>/src/lib/connect.ts` | forge (initial), you (after) | only if missing |

Rule of thumb: the `src/gen/` and `src/generated/` directories are
regenerated every cycle. Everything else is yours to edit once it
lands.

## Why pnpm only

- `workspace:*` is a pnpm-specific protocol. npm and yarn classic use
  different conventions that don't compose with React Native's Metro
  bundler.
- pnpm's content-addressable store means N frontends sharing N copies
  of `react-native` cost the disk space of one copy.
- forge doesn't generate a `package-lock.json` or `yarn.lock`; only
  `pnpm-lock.yaml` is supported in workspace mode.
- A JS package outside the workspace that keeps its own `package-lock.json`
  or `yarn.lock` is reported by `forge project audit` (`lockfiles`, a
  warning): make it a workspace member, or convert its lock to pnpm.

## See also

- `frontend` skill — single-frontend dev loop, component library,
  React Query patterns.
- `proto` skill — what changes in `proto/services/<svc>/v1/` flow
  through buf into `packages/api/src/gen/`.
