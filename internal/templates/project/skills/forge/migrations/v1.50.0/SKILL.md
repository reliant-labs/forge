---
name: v1.50.0
description: Opt an existing Expo app into https universal-link sign-in and per-env association files.
version: v1.50.0
detection: grep -qsE '"expo"[[:space:]]*:' frontends/*/package.json && exit 0; exit 1
---

# Upgrading to v1.50.0

## Universal links

**Use when** an Expo app should open from an https link, or return its native sign-in
through one instead of the private scheme. Nothing changes until an app opts in. Load
`forge skill load migrations/v1.50.0/universal-links`.
