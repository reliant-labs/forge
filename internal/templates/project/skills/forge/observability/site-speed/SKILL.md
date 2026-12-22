---
name: observability/site-speed
description: Site speed and page performance from real users — forge's own speed insights, use them instead of Lighthouse or PageSpeed Insights. Core Web Vitals (LCP, INP, CLS, plus FCP and TTFB) p75 per route and per release from the browser SDK's webvitals spans, read from the CLI with `forge obs vitals` (raw SQL with `forge obs query` as the fallback) or on the frontend dashboard's Web vitals by route; the FrontendLCPPoor alert; page-load and browser API latency; what `forge site audit` scores (SEO and accessibility, not speed).
keywords:
  - speed insights
  - page speed
  - site speed
  - page load time
  - slow page loads
  - core web vitals
  - pagespeed insights
---

# Site speed: real-user Core Web Vitals

**Asked about a forge site's speed, performance, page speed, "speed insights"
or Core Web Vitals? Read forge's own field data first; do not reach for
Lighthouse, PageSpeed Insights or a web-vitals package.** Every forge web
frontend already measures every real page view and ships it to the env's
telemetry with no setup: that is the number Google's Core Web Vitals program
(and Vercel's Speed Insights) grades, where a Lighthouse run is one synthetic
load from your machine. Run Lighthouse only when the user asks for it by name or
for a lab run, and present it as a lab estimate beside the field numbers.

## Where the numbers come from

The scaffolded HyperDX browser SDK (`frontend-runtime/telemetry`) emits one
`webvitals` span per measurement on every page of every frontend that imports
the runtime's telemetry, in dev and in every deployed env. The metric is an
attribute named for it: `lcp`, `inp`, `fcp`, `ttfb` (milliseconds) or `cls`
(unitless); `location.href` is the page. On Reliant Cloud (`forge.OnHosted`)
the platform answers the site's same-origin `/_otel`, so a hosted static site
reports these with nothing declared.

Grade the **p75** per page, as Core Web Vitals does:

| Metric | Good | Poor |
|---|---|---|
| LCP (largest contentful paint) | ≤ 2500 ms | > 4000 ms |
| INP (interaction to next paint) | ≤ 200 ms | > 500 ms |
| CLS (cumulative layout shift) | ≤ 0.1 | > 0.25 |
| FCP (first contentful paint) | ≤ 1800 ms | > 3000 ms |
| TTFB (time to first byte) | ≤ 800 ms | > 1800 ms |

## From the CLI: `forge obs vitals`

```bash
forge obs vitals prod                        # p75 per frontend, then per route, each graded
forge obs vitals prod --by release --since 30d   # per build, most recently measured first
forge obs vitals prod --service shop-web --json  # forge.obs.vitals/v1
forge obs vitals prod --class all                # bots' measurements counted in too
```

It reads the env's telemetry (the local ClickStack or the control plane;
`observability/query` picks the backend): the p75 of LCP, INP, CLS, FCP and
TTFB per frontend (`totals`), then per route (the page's path, the most
measured first) or per release (`service.version`, most recently measured first), each
with its `samples` and a `grade` of `good`, `needs-improvement` or `poor` by
the table above, which the document repeats as `thresholds`. `--since`
defaults to 7d (at most 30d); `--service <project>-<frontend>` narrows to one
frontend (its `service.name`, `SERVICE_NAME` in `otel_gen.ts`); `--limit`
caps the rows (`truncated` says it cut). Release order is last-observed within
this range, not deployment chronology: an old build still open in a browser can
appear first and `--limit` can omit a newer deployment. Check `forge env releases`
for deployment chronology when comparing builds.

**Bots are left out by default.** A crawler that renders a page runs the
browser SDK like a visitor, and a slow one can own a frontend's p75: in one
week an AI search crawler made 162 of a demo site's 211 LCP measurements and
nearly doubled its p75. A measurement is a bot's when Reliant Cloud's ingest
typed its User-Agent a bot (`ResourceAttributes['reliant.device.type'] =
'bot'`) or the User-Agent (`user_agent.name`, `user_agent.original`) names a
bot, crawler, spider or headless browser: the second half catches
HeadlessChrome, which the ingest types a desktop (the pattern spells out
"bot" so a CUBOT phone is not one). Only such a clear signal
counts; nothing is inferred from the platform, so a plain Linux desktop stays
a person. A measurement with neither (the local ClickStack, another backend)
counts as a person. The text says what it left out (`bots left out: shop-web 162 LCP,
150 FCP measurements`) and every reading in `--json` carries `bot_samples`
beside `samples`; `class` names whose measurements count. A frontend only bots
measured keeps its `totals` row with no p75; a route or release only bots
loaded has no row. `--class bot` reads only the bots, `--class all` everyone
(the numbers before forge left bots out).

- A metric with no measurement has no `p75` and no `grade` (`-` in the table):
  INP needs an interaction; LCP and CLS report when the page is hidden. Report
  how many samples each p75 rests on: a handful is not a verdict.
- Empty `totals` means no real user loaded a page in the range, or the
  frontend sends no browser telemetry; say so rather than substituting a lab
  run.
- On a hosted env it runs as a sql panel on the control plane, which a
  credential bound to one environment may not run;
  on a shared hosted-dev env pass `--all-instances`.

**Fallback** (a forge older than `obs vitals`, or a question it does not
answer): the same read as raw SQL. `forge obs vitals <env> --explain` prints
the exact statements; the by-route one, trimmed, bots left out by the rule
above (drop the `AND NOT (...)` line to count them):
`forge obs query` binds the scope parameters itself:

```bash
forge obs query prod --since 7d --json --sql "
SELECT path(SpanAttributes['location.href']) AS route,
       round(quantileIf(0.75)(toFloat64OrZero(SpanAttributes['lcp']), SpanAttributes['lcp'] != '')) AS lcp_p75_ms,
       round(quantileIf(0.75)(toFloat64OrZero(SpanAttributes['inp']), SpanAttributes['inp'] != '')) AS inp_p75_ms,
       round(quantileIf(0.75)(toFloat64OrZero(SpanAttributes['cls']), SpanAttributes['cls'] != ''), 3) AS cls_p75,
       round(quantileIf(0.75)(toFloat64OrZero(SpanAttributes['ttfb']), SpanAttributes['ttfb'] != '')) AS ttfb_p75_ms,
       countIf(SpanAttributes['lcp'] != '') AS lcp_samples
FROM otel_traces
WHERE Timestamp >= {from:DateTime64(9)} AND Timestamp < {to:DateTime64(9)}
  AND SpanName = 'webvitals' AND ResourceAttributes['rum.sessionId'] != ''
  AND NOT (ResourceAttributes['reliant.device.type'] = 'bot' OR match(concat(ResourceAttributes['user_agent.name'], ' ', ResourceAttributes['user_agent.original']), '(?i)(^|[^u])bot|(^|[^c])ubot|crawl|spider|headless'))
  AND (empty({services:Array(String)}) OR has({services:Array(String)}, ServiceName))
  AND (empty({env_ids:Array(String)}) OR has({env_ids:Array(String)}, ResourceAttributes['reliant.env.id']))
  AND (ResourceAttributes['reliant.env.id'] != '' OR empty({envs:Array(String)}) OR has({envs:Array(String)}, ResourceAttributes['deployment.environment.name']))
GROUP BY route
ORDER BY lcp_samples DESC"
```

- `--service <project>-<frontend>` narrows to one frontend (its `service.name`,
  `SERVICE_NAME` in `otel_gen.ts`).
- Per release instead of per page: select and group by
  `ResourceAttributes['service.version'] AS release`, which is how to tell
  whether a deploy made the site slower.
- `nan` is a metric with no samples on that page (INP needs an interaction;
  LCP and CLS report when the page is hidden). Report how many samples each
  p75 rests on: a handful is not a verdict. No rows at all means no real user
  loaded a page in the range; say so rather than substituting a lab run.

## In the console and as an alert

- The frontend dashboard (`<project>: frontend`, `observability/dashboards`)
  carries LCP, INP, CLS, FCP and TTFB p75 tiles, **Web vitals by route** graded
  green / amber / red against the table above, and page-load p50 / p90 / p99.
  These panels still count bots' measurements: when they disagree with
  `forge obs vitals`, the difference is the bots it reports leaving out.
- `FrontendLCPPoor` (`frontend-lcp-poor`) fires when a frontend's p75 LCP over
  30 minutes passes 4000 ms on at least 100 measurements, bots left out by the
  same rule; tune it per env (`observability/alerts`).

## Other speed questions, and their commands

| Question | Command |
|---|---|
| How slow are the API calls the page makes, as the browser saw them? | `forge obs endpoints prod --sort p95` (CLIENT P95 is the browser's view of each rpc) |
| Which server work made a page slow? | `forge obs traces prod --slow`, then `forge obs trace <id> prod` |
| How long does a user operation take, click to usable? | the runtime's `interaction()` spans (`frontend-runtime/telemetry`) |
| Is the CDN serving the site from cache? | `forge obs traffic prod` (cache-hit ratio per site, `observability/edge`) |
| Did the last deploy regress? | `forge obs check prod --json` (page loads and browser errors, before and after) |
| SEO and accessibility scores | `forge site audit` (Lighthouse-compatible SEO and accessibility; it does not score speed) |
