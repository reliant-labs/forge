# Generated Metro / pnpm candidate evidence

Experimental only; no public scaffold option or dependency policy is changed.
Generate standalone and workspace trees with `TestNativeCandidatePrepareExports`
and provision pnpm 12.15.0, Uniwind 1.14.1 and Tailwind 4.3.5. Run
`node <checkout>/internal/generator/nativecandidate/tests/metro-composition.cjs <generated-app>`
for each app. The probe calls the actual wrapped resolver and dev-server
middleware: `.js` -> `.ts` fallback and the Forge log endpoint are retained.
It also demonstrates that Uniwind replaces `transformerPath`. An integration
must explicitly reject an authored custom transformer or compose it and test
that composition; this experiment does neither automatically.

## Release-age blocker observed

On the generated trees, `pnpm install --lockfile-only` automatically appended
`@reliantlabs/forge-web-runtime@0.14.15` to `minimumReleaseAgeExclude` in both
workspace manifests. Frozen installs passed with that exclusion, but **are not
proof of an install without a release-age bypass**. Removing the exclusion and
rerunning frozen installs reused pnpm's cached policy verification, so that is
not independent proof either. Do not copy the generated exclusion or treat those
installs as satisfying the security gate. Retry after the dependency is old
enough, with strict release-age enforcement configured before lock generation
and a fresh policy verification cache; preserve the generated build allowlist.
The experiment has not produced a clean frozen lock under those conditions.
