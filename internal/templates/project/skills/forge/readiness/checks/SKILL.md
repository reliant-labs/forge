---
name: readiness/checks
description: The index of the 57 checks behind the readiness score. The nine areas, which checks are key, which sub-skill holds each area, how to pick a result, the commands that read CI history and merge rules, and the traps that make a green build misleading. Any language, host or CI.
emit: both
applies: any
---

# Readiness checks

Step 2 of `readiness`. Its rules apply here: read by default, and ask before you
run anything, use the owner's login or contact a live system.

## The areas

Load all three sub-skills. Each lists its checks with why they matter, how to
check them and the usual fix.

| Load | Area | Checks | Key checks | Most points |
|---|---|---|---|---|
| `readiness/checks/code` | Change management | 3 | 2 | 5 |
| | Linting | 6 | 2 | 8 |
| | Testing | 7 | 2 | 9 |
| `readiness/checks/shipping` | Releases | 10 | 2 | 12 |
| | Compatibility | 6 | 4 | 10 |
| | Data | 5 | 2 | 7 |
| `readiness/checks/running` | Security practices | 6 | 1 | 7 |
| | Observability | 8 | 3 | 11 |
| | Website and analytics | 6 | 0 | 6 |
| | **All** | **57** | **18** | **75** |

Key checks are marked **(key)** and count double. Don't add, drop or re-weight
checks to suit a result.

## Pick a result

| Result | Use it when |
|---|---|
| **In place** | You saw it working, within about the last 3 months |
| **Partly** | It exists with a real gap: it runs only on laptops, covers some of the code, or was last seen working too long ago |
| **Gap** | You looked where it would be and it isn't there, or it's there and failing |
| **Not visible** | You couldn't see it, even after asking the owner |
| **Does not apply** | The product has no use for it. Say why |

- **A Gap needs a search that would have found it.** Write down what you
  searched. After a light search, the result is Not visible.
- **Date the evidence.** For In place, say when it was last seen working. If
  that's more than about 3 months ago, or the setup has changed since, use
  Partly unless something newer supports it. For a merge rule or a public page,
  the date is the day you looked.
- **One fact scores once.** If it fits two checks, use the one where it matters
  most. If the other check then has no evidence of its own, it does not apply:
  say which check covers it.
- **More than one way to release?** Score each check on the weakest path users
  depend on, and name the path.
- **Ask before you leave anything Not visible.** "No" is a Gap. A specific
  answer counts: what, when, and where to see it. Mark it "the owner told us",
  and date it like any other evidence.
  A bare "yes" or "I think so" stays Not visible, and a key check left that way
  is listed beside the overall score.

## Read CI history and merge rules

These use the owner's login, so get approval first. Replace `main` with the
default branch. On another host, use its API or web pages, or ask for an export.

```bash
# GitHub
gh pr list --state merged --base main --limit 40 --json number,title,author,mergedBy,latestReviews,statusCheckRollup
gh pr checks <number> --required                          # which checks had to pass
gh api 'repos/{owner}/{repo}/rules/branches/main'         # rules on the branch
gh api 'repos/{owner}/{repo}/branches/main/protection'    # needs admin access
gh run list --branch main --limit 100 --json workflowName,event,conclusion,attempt,createdAt,url
gh run list --event schedule --limit 50 --json workflowName,conclusion,createdAt,url
gh run view <run id> --log                                # read it for green runs too
gh run view <run id> --attempt 1                          # the first try of a re-run

# GitLab
glab api 'projects/:id/merge_requests?state=merged&target_branch=main&per_page=40'
glab api 'projects/:id/protected_branches'
glab api 'projects/:id/pipelines?ref=main&per_page=100'
glab api 'projects/:id/pipelines?source=schedule&per_page=50'
```

## Traps: when green isn't green

Check these before you give any CI check **In place**.

| Trap | How to catch it |
|---|---|
| A job passes while its log is full of failures | Open the log of a green run. Look for `\|\| true`, `continue-on-error` and `allow_failure` |
| A test step passes but ran nothing | Look for "skipped", "0 collected" or "no tests" in its log, and compare the number that ran with the number that exist |
| One failure looks like many | Count distinct failures, not log lines. The same one can be logged several times |
| A job starts commands in the background, then waits | A plain shell `wait` succeeds even if they failed. Each one must be waited for by its ID |
| Browser tests skip in CI unless a variable is set | Compare how many tests ran with how many exist. Search the tests for skips that read the environment |
| A word in the commit message skips the tests | Search recent commits for `[skip ci]`, and the CI files for conditions on the message |
| Re-runs hide first failures | Look for runs with more than one attempt, and open the first |
| A check runs but isn't required | Compare each check with the required list. That list may be visible only to admins, so ask if you can't see it |
| A required job is skipped | Some hosts count a skipped job as passed. Check the conditions on the job |

## Next

Go back to `readiness` for step 3 (ask the owner) and step 4 (try to disprove
each result). Don't work out the score before both.
