---
name: readiness/report-card
description: The report card the readiness review ends with. The five results and when to use each, the Markdown template (scope and limits, at a glance, fix these first, details by area, how sure we are), an example finding, and the checks to make before handing it over.
emit: both
applies: any
---

# The readiness report card

Step 5 of `readiness`. Fill this in after the findings have been challenged.

## Results

Give each area one result. Don't add a letter grade or an overall score: they
hide the one thing that matters most.

| Result | Use it when |
|---|---|
| **Strong** | You saw evidence that it works well, over time |
| **Good** | You found no problem that matters to users, only small gaps |
| **Needs attention** | At least one confirmed finding matters to users |
| **Partly visible** | You saw some of it, but an important part is unknown |
| **Not visible** | You couldn't see it, and the owner hasn't told you |

- A confirmed problem outranks a gap in what you could see. Use **Needs
  attention** and list what you couldn't see in the details.
- "Not visible" is about the review, not the app. Never write "missing" for
  something you couldn't see. In an owner's own review it should be rare: ask
  first, then say how to check.
- If the product has no such area, such as a library with no website, keep the
  row, write "Does not apply" and say why.

## Template

```markdown
# Production readiness report card: <product>

**Date:** <date>
**Covers:** <repos and commits, environments, live site>

<What you read, what you ran with approval, and what you didn't run. Say that
this is a review, not a penetration test or a compliance audit.>

## At a glance

| Area | Result | In one line |
|---|---|---|
| Change management | **<result>** | <the most useful fact> |
| Releases and rollback | **<result>** | |
| Data | **<result>** | |
| Testing | **<result>** | |
| Observability | **<result>** | |
| Analytics | **<result>** | |
| Security | **<result>** | |
| Compliance evidence | **<result>** | |
| Website | **<result>** | |

## Fix these first

1. **<The fix, as an action.>** <Why it matters, in one sentence.>

## Details

### <Area>: <result>

- <What's good, with evidence.>
- **<The finding, in one sentence.>** <What you saw, with a link or file:line.>
  - **Effect:** <who it affects, and what it costs them>
  - **Fix:** <the smallest change that solves it>
- **The owner told us:** <answers you didn't check yourself>
- **To check:** <what you couldn't see, and how the owner can check it>

## How sure we are

<Who challenged the findings, how many were dropped and why. What rests on
reading alone. What the owner told you that you didn't verify.>
```

Put at most three items under "Fix these first". They must be confirmed, matter
to users, and appear in the details with their evidence. Write "Nothing urgent"
if none qualify.

## An example finding

From a report on an invented product, Acme Invoices:

> - **A failed payment notification is logged and then lost.**
>   `src/webhooks/payments.ts:48` catches the error and still answers "200 OK",
>   so the payment provider never sends it again.
>   - **Effect:** a customer pays, but their invoice stays unpaid until someone
>     spots it.
>   - **Fix:** answer with an error when saving fails, so the provider retries.
>     Ignore notifications you've already handled.

It says what happens, where, who it hurts and what to change. "Improve error
handling" would say none of that.

## Before you hand it over

- Every area has a row, and every "Strong" has evidence behind it.
- Every finding has evidence, an effect and a fix, and survived step 4.
- No secret values, customer data or passwords appear anywhere.
- Nothing claims the app meets or fails a standard.
- Checks that didn't run say "not run".
- Links and line numbers match the commit named at the top.
- The top findings are still true on the latest commit.

Then offer to fix the first item, as `readiness` step 5 describes.
