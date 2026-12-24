---
name: readiness/checks
description: The checklist behind the readiness review. For each of the nine areas (change management, releases and rollback, data, testing, observability, analytics, security, compliance evidence, website) it says what to look at, how to check it, what good looks like and the trap that produces false findings. Any language, host or CI.
emit: both
applies: any
---

# Readiness checks, by area

Step 2 of `readiness`. Its rules apply here: read by default, and ask before you
run anything or contact a live system.

Cover every area. Skip a line that doesn't fit the stack, but say so if that
leaves a gap.

The commands are examples for GitHub (`gh`) and GitLab (`glab`). On another
host, use its API or web pages, or ask the owner for an export. They use the
owner's login, so get approval first. Replace `main` with the default branch.

## Change management

**Look at:** the last 40 or so merged changes, branch rules, code owners.

**Check:**

```bash
gh pr list --state merged --limit 40 --json number,title,author,mergedBy,latestReviews,statusCheckRollup
gh api 'repos/{owner}/{repo}/rules/branches/main'         # rules that apply to the branch
gh api 'repos/{owner}/{repo}/branches/main/protection'    # needs admin access
glab api 'projects/:id/merge_requests?state=merged&per_page=40'
glab api 'projects/:id/protected_branches'
git log --first-parent --since='3 months ago' --format='%h %an %s' origin/main   # after git fetch origin
```

- How many changes had a human approval? Did checks pass before the merge?
- Can someone push straight to the default branch, or skip the checks?
- Compare the plan with what shipped. Read the "rollout", "rollback" and
  "follow-up" notes in the changes behind recent releases. Was each one done?

**Good:** checks must pass to merge, risky changes get a second person, and
follow-ups get finished or tracked.

**Trap:** one person merging their own work is normal on a team of one. Some
rules are visible only to admins, so an empty answer isn't proof there are none.

## Releases and rollback

**Look at:** the build, publish and deploy jobs, release notes, version tags,
and any runbook.

**Check:**

- Does publishing or deploying wait for the tests on the same commit?
- Can you tell which commit is running in production?
- Is the same build promoted between environments, or rebuilt for each?
- Can the previous version run on the current database? Compare the migrations
  between the last two releases.
- Are there written steps to undo a release? Ask when they were last used.
- Read the log of a **successful** release too, looking for steps that failed.

**Good:** a release is one tested build with a known commit, and undoing it
takes minutes and has been practised.

**Trap:** before you call a release untested, look for other runs. A run on a
branch or pull request may have tested the same files. Compare the trees with
`git rev-parse <commit>^{tree}`.

## Data

**Look at:** migrations from the last six months, the database settings in the
infrastructure code, backup and retention docs.

**Check:**

- Find dropped or renamed columns, rewrites of large tables, indexes that lock
  the table while they build, and backfills in one transaction.
- Do migrations run before, during or after the new code starts? What happens
  if one fails halfway?
- Do money, stock and permission changes use transactions? Is a retried request
  or webhook safe to handle twice?
- **Ask:** are backups on, how much data could be lost, and when was the last
  test restore?

**Good:** the old and new code can both run during a migration, and a restore
has been tested recently.

**Trap:** read every later migration before you report one, as a later file
often fixes it. Managed databases usually have backups the repo doesn't show.

## Testing

**Look at:** what kinds of tests exist, what CI runs on each change, skipped
tests, and scheduled jobs.

**Check:**

```bash
gh run list --branch main --limit 100 --json workflowName,event,conclusion,createdAt,url
gh run list --event schedule --limit 50 --json workflowName,conclusion,createdAt,url
glab api 'projects/:id/pipelines?ref=main&per_page=100'
glab api 'projects/:id/pipelines?source=schedule&per_page=50'
```

- How often does the default branch fail, and how long does it stay broken?
- Has any scheduled job been failing for days without anyone noticing?
- Are the paths that matter most tested: sign-up, payment, permissions, and
  whatever the product is for?
- Do tests use the same kind of database as production?
- Do failing tests block a merge, or are they allowed to fail?

**Good:** the main user paths are tested on every change, and a red default
branch gets fixed the same day.

**Trap:** no coverage target isn't the same as poor coverage. Open the log
before you report a failed job.

## Observability

**Look at:** error tracking, logs, traces, health checks, background jobs, and
any alert rules kept in code.

**Check:**

- Trace one real failure from start to finish: where it's caught, what's logged,
  and who finds out.
- Do logs carry a request ID, and stay free of passwords, tokens and personal
  data?
- What does the health check prove? Follow it through the proxy to the code. Many
  only prove that the process is running.
- When a background job fails, is it retried, kept, reported or lost? What
  happens when a scheduled job doesn't run at all?
- **Ask:** which alerts exist, who gets them, and when did one last fire?

**Good:** the team hears about a failure before a customer reports it, and can
find the cause from the logs.

**Trap:** alerts often live in a cloud console or a monitoring tool. Write "the
code has no alert rules", never "there are no alerts", until the owner has
answered. If alerts are missing, suggest adding them in the tool they already
use.

## Analytics

**Look at:** analytics scripts on the site, and product events in the code.

**Check:**

- Can the owner see how many people sign up, reach the main feature and come
  back?
- Is each key step recorded once, and still recorded after the last redesign?
- Do events contain personal data? Does the consent banner control what loads?

**Good:** a few events that answer real questions, and somebody looks at them.

**Trap:** analytics can run on the server, through a proxy or only after
consent, so an absent script proves nothing. Match on script addresses, not on
words in the page.

## Security

This is a review, not a penetration test. Say so in the report.

**Look at:** access checks, secrets, dependencies, CI permissions, and default
settings.

**Check:**

- **Access:** pick a few routes that read or change customer data. Does each one
  check who is asking **and** that the record is theirs? Look for admin routes
  with no check, and for database access rules that are switched off.
- **Secrets:** list suspicious file names without opening them:

  ```bash
  git ls-files | grep -iE '(^|/)\.env($|\.)|\.(pem|p12|pfx|key)$|credentials|service-account'
  ```

- **CI:** what can its tokens do? Does code from outside contributors ever run
  with secrets? Are third-party actions and images pinned to an exact version?
- **Defaults:** default passwords, debug modes and exposed ports in install and
  deploy files.
- **Input:** SQL or shell commands built from user input, uploads, and URLs the
  server fetches for a user.
- **Scan, if approved.** If the repo already has a scanner, read its latest
  results first. Otherwise this one needs no forge project:

  ```bash
  forge security scan . --json             # exit 0: nothing blocks, 1: a finding blocks, 2: something didn't run
  forge security scan . --history --json   # look for secrets in every commit too
  ```

  Exit 2 is never a pass. Exit 1 can also hide a scanner that didn't run, so
  read `coverage` in the JSON every time. The report leaves out secret values;
  check that any other scanner you use does too.
- **Live site, if approved:** the HTTPS redirect, security headers, cookie flags
  and public source maps. Check email protection with `dig +short TXT <domain>`
  and `dig +short TXT _dmarc.<domain>`.

**Good:** every request for customer data is checked against its owner, secrets
stay out of git, and known serious vulnerabilities get fixed or have a written
reason.

**Traps:**

- Some keys are public by design: Stripe `pk_`, Firebase web config, Supabase
  anon keys, Sentry DSNs. For Firebase and Supabase, check the access rules
  behind the key instead.
- A security policy can be set in a `<meta>` tag or by the proxy, not only in
  the app.
- The plain scan reads files on disk, including ones git ignores. Run
  `git ls-files <file>` before you call a secret committed. `--history` reads
  commits instead.
- A vulnerable package may not be used at run time. Say what you know.
- Exemptions can hide findings. List any you find in `.gitleaksignore`,
  `.gitleaks.toml`, `gitleaks:allow` comments, a `forge.yaml` or another
  scanner's settings.
- If you didn't run a scan, write "not run". That isn't a clean result.

## Compliance evidence

**Look at:** privacy policy, terms, data-processing agreement, list of
subprocessors, security contact, audit log, and release records.

**Check:**

- Does the privacy policy match the services the code sends data to?
- Can a customer's data be exported and deleted? Follow the code, including
  copies in logs, files and other services.
- Is there a record of who changed what, both in the product and in production?
- Do releases come with an SBOM (a list of what's inside), a signature or
  provenance (proof of where it was built)?
- **Ask:** has a customer or auditor asked for anything the team couldn't
  provide?

**Good:** the documents match what the code does, and the evidence is easy to
find.

**Trap:** never say the app meets or fails a standard. List the evidence and the
gaps, and leave the judgement to an auditor or lawyer.

## Website

Get approval first. Load a few pages one at a time, as a visitor would: home,
pricing, one feature page, one article, and one made-up address.

**Check:**

- Titles, descriptions, and the preview shown when a link is shared. Look for
  addresses that still point to `localhost` or a test site.
- Broken links and images, and forms that go nowhere.
- Does the made-up address return "404 Not Found", or say that all is well?
- Is it usable on a phone and with a keyboard? How heavy is the first load?
- For a fuller check, if approved:

  ```bash
  forge site audit https://example.com --max-pages 20   # a live site
  forge site audit dist                                 # a build directory, with no live requests
  ```

  Accessibility is scored only with `--browser` and axe-core installed.
  Otherwise write "not run". `--json` leaves out the notes about skipped pages
  and links, so read the plain output too.

**Good:** pages load quickly, shared links look right, and missing pages say so.

**Trap:** load a page twice before you report it. Tests, caches and consent
banners change what each visit shows. A page that builds itself in the browser
can look empty in the raw HTML.

## Next

Go back to `readiness` for step 3 (ask the owner) and step 4 (try to disprove
each finding). Don't write the report before both.
