# Internal native Uniwind candidate — not scaffolded

This experiment ports the actual `pkg/components/native` Button and Input prop contracts to Uniwind, and adds a deliberately narrow platform `Alert` confirmation API. It is not in the native registry, no public option selects it, and neither workspace nor standalone output changes. Do not treat this as release-ready.

## Run

`npm ci && npm test && npm run typecheck` checks rendered props with mocked RN hosts and typechecks against RN 0.88.2. `npx expo export --platform all --clear` builds the isolated Expo 58/Uniwind 1.14.1 demo without a device. The render tests do not prove actual native hit handling, styling, focus, or assistive technology behavior. React 19 warns that react-test-renderer is deprecated; replace the mock harness with supported RNTL/native integration before shipping.

CSS is in `styles/`, a source-only directory, with `source(none)` and explicit `@source '../src'`: do not put CSS at project root where Uniwind 1.14.1 recursively scans generated/platform/dependency trees. Metro here is an isolated demonstration, not Forge's real template; any later integration must wrap the existing template without losing its workspace resolution, TS fallback resolver, or devlog middleware.

## Boundaries and remaining proof

The existing workspace generator copies the registry to `packages/ui-native` once and preserves owned edits; standalone uses raw RN. N1's shared installer, layout tests, migration/ownership behavior and imported hooks are deliberately not changed or prerequisites for these components. The CSS theme values mirror the present native palette, while native-only color props (placeholder and spinner) use `src/tokens.ts`; there is not yet a shared oracle or drift test against web/native tokens. Establish one before integration. Tailwind default radius/spacing/text metrics need a design-token parity audit (native md radius is 6, for example), including contrast of all variant combinations; class compilation alone does not establish visual parity.

Input supplies `placeholderTextColor` based on system scheme (or the caller's override) independently of the accessibility label. Minimum height replaces fixed height for scaled text; actual large-font layout needs iOS and Android validation. The previous Android fixture found a dark-placeholder contrast failure, and did not establish TalkBack traversal, disabled announcement, modal focus, or pressed appearance. This candidate has not been run on a device. Verify light/dark, large type, VoiceOver/TalkBack traversal, actual disabled press suppression, Android back/dismiss, platform dialog focus and return, and visual colors on both platforms. Native Alert is intentionally only confirmation/cancellation; no generic modal or promised focus-management contract. Check cancel callback semantics on each platform.

Before any integration also add integration tests that run generated workspace and standalone builds, real Uniwind styling/interaction tests, repository lint and the full applicable Forge gate. No public opt-in or default switch is included.
