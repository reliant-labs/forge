---
name: migration-v1.50.0-universal-links
description: Opt an existing Expo app into https universal links, association files and https sign-in.
version: v1.50.0
---

# v1.50.0 — Universal links for an Expo app

`ClientApp.universal_link` is an exact https URL the app claims. It is independent of
`sign_in`: with it the app is a deep-link target and forge renders its association files;
with `sign_in = True` as well, sign-in returns through it. New optional fields:
`apple_team_id`, `android_cert_fingerprints` and `associated_site` (an app that opts into
https sign-in). `forge skill load deploy/managed-identity/mobile/app-links` names each,
and the debug and release keys.

## Opt in to https universal links

An existing app opts in per app, and nothing changes until it does:

1. Declare `universal_link`, `apple_team_id` and the env's `android_cert_fingerprints` on its
   `ClientApp`.
2. Copy `plugins/with-forge-links.js` and `tests/with-forge-links.test.js` from a freshly
   scaffolded Expo frontend, and add `"./plugins/with-forge-links"` to `plugins` in `app.json`.
3. `redirect.ts` takes the link (`EXPO_PUBLIC_FORGE_UNIVERSAL_LINK`, injected by
   `forge env up`) and picks it on Android and iOS 17.4+; `browser.ts` passes
   `preferUniversalLinks: true` for an https redirect beside `createTask: false`:
   `openAuthSessionAsync(url, redirect, { createTask: false, preferUniversalLinks: redirect.startsWith("https://") })`.
4. Serve the association files on the link's host, per env (`forge env deploy`), then rebuild
   the dev client: the entitlement and intent filter are native config.
