---
name: observability/instrument/android
description: Instrument an Android app (Kotlin, Java) for `forge obs` — the OpenTelemetry Android agent (io.opentelemetry.android:android-agent via opentelemetry-android-bom, OpenTelemetryRumInitializer with httpExport to the publishable app key `forge obs client-key` prints for a forge.ClientApp on Reliant Cloud (a relay elsewhere), resource overrides for service.name, service.version = versionName+versionCode, app.build = versionCode and deployment.environment.name), the agent's session.id and built-in crash instrumentation (app.crash, an issue and a crashed session), OkHttp client spans, caught errors as ERROR records with exception.* and error.group, ApplicationExitInfo, crash-free sessions and users per build (`forge obs builds --client`) and a verdict per build (`forge obs check --client`), product events, and what forge cannot do for an app.
emit: both
applies: any
---

# Android

The contract and the tiers are in `observability/instrument`. An app is a
client: **the ingest token never goes in the APK**. On Reliant Cloud, declare
the app as a `forge.ClientApp` and build the endpoint of its publishable key
into it:

```bash
forge obs client-key prod corewake-android   # forge.ClientApp {name = "corewake-android", platform = "android", app_id = "com.corewake.app"}
```

Elsewhere (your own OTLP backend, a control plane without app keys), export
to a relay you run (`observability/instrument`, "Clients: the token never
ships in an app"). Estimate: about an hour with an app key, half a day more
with a relay.

`forge obs init --lang android --write` writes `Telemetry.kt`: the agent set-up
and `AppLog.error` below, as `Telemetry.start(...)` and `Telemetry.error(...)`.

## Tier 0: the agent

```kotlin
// app/build.gradle.kts — 1.9.0 was current when this was written; pin what you test
dependencies {
    implementation(platform("io.opentelemetry.android:opentelemetry-android-bom:1.9.0-alpha"))   // the BOM carries -alpha; android-agent resolves to 1.9.0
    implementation("io.opentelemetry.android:android-agent")
}
```

```kotlin
class App : Application() {
    lateinit var rum: OpenTelemetryRum

    override fun onCreate() {
        super.onCreate()
        val info = packageManager.getPackageInfo(packageName, 0)
        rum = OpenTelemetryRumInitializer.initialize(
            context = this,
            configuration = {
                httpExport {
                    // `forge obs client-key prod corewake-android` prints it (publishable:
                    // no authorization header); elsewhere your relay. Never the ingest token.
                    baseUrl = BuildConfig.OTEL_ENDPOINT
                }
                resource {
                    put("service.name", "corewake-android")       // the forge.ClientApp's name
                    put("service.version", "${info.versionName}+${PackageInfoCompat.getLongVersionCode(info)}")
                    put("app.build", PackageInfoCompat.getLongVersionCode(info).toString())   // the build obs builds keys on
                    put("deployment.environment.name", BuildConfig.DEPLOY_ENV)
                    put("service.namespace", "shop")
                }
            },
        )
    }
}
```

By default the agent names the service after the app's label and sets
`service.version` to `versionName` alone; override both as above, so each
build is its own release. It stamps `session.id` on every span and record
(what crash-free sessions count). It records activity and fragment lifecycles, ANRs,
slow and frozen frames, network changes, startup, and crashes, buffers to disk
while offline and batches exports. OkHttp calls become CLIENT spans that carry
`traceparent` to your backend:

```kotlin
val client = OkHttpTelemetry.builder(rum.openTelemetry).build()
    .newCallFactory(OkHttpClient.Builder().build())
```

An app sends no SERVER spans, so its own requests are never "endpoints" in
forge; your backend's spans are.

## Crashes

The crash instrumentation (on by default with the agent) writes each uncaught
exception as a log record with event name `app.crash`, `exception.type` (the
class), `exception.message`, `exception.stacktrace` and the session it ended.
It sets **no severity**; forge counts such a record as a crash, a crashed
session and an issue (the issue locally now, on Reliant Cloud once its
control plane adopts it; a relay's `transform/crashes` makes it FATAL for any
other backend). Crashes group by exception class and message until the
build's R8 mapping is filed; a release build obfuscated by R8 reports renamed
classes and methods (`a.b.c`). File the mapping of every build you ship:

```bash
./gradlew :app:bundleRelease
forge obs client-symbols upload prod corewake-android --build "$VERSION_CODE" \
  app/build/outputs/mapping/release/mapping.txt
```

`--build` is the `versionCode` the app reports as `app.build`. With it filed,
Java and Kotlin stacks retrace to the original classes, methods, files and
lines (inlined frames included, as R8's `retrace` prints them), the exception
type is deobfuscated, and an issue groups by its first in-app frames: crashes
in different places are different issues. `forge obs issue <id>` shows the
frames. A hosted env files the mapping in the platform registry, any other env
in `.forge/client-symbols/<env>/`; on Reliant Cloud the grouping needs a
control plane that reads it.

## Tier 1: issues from caught errors

```kotlin
object AppLog {
    private val logger by lazy {
        (applicationContext as App).rum.openTelemetry.logsBridge.loggerBuilder("app").build()
    }

    fun error(message: String, t: Throwable, group: String? = null) {
        val attributes = Attributes.builder()
            .put("exception.type", t.javaClass.name)
            .put("exception.message", t.message ?: "")
            .put("exception.stacktrace", t.stackTraceToString())
        if (group != null) attributes.put("error.group", group)
        logger.logRecordBuilder()
            .setSeverity(Severity.ERROR)
            .setBody(message)                   // a template: ids go in attributes
            .setAllAttributes(attributes.build())
            .emit()
    }
}
```

(`applicationContext` stands for however your app reaches its `Application`.)
`io.opentelemetry.api.logs.Severity` and `io.opentelemetry.api.common.Attributes`
come with the agent's dependencies.

## Exits: ApplicationExitInfo

The crash handler never sees a native crash, an ANR, or the system killing the
app. Android records every exit of the app's process, and forge counts them
per build as **crash-free exits**, the Android twin of MetricKit's on iOS: a
`crash`, `crash_native`, `anr` or `initialization_failure` exit is a crash;
the user's and the system's (`low_memory`, `user_requested`, ...) are not.

```kotlin
object AppExits {
    private const val PREFS = "app_exits"

    // At every launch, before anything else can crash: record this process's
    // build, so the exit reported at the NEXT launch names it.
    fun recordBuild(context: Context) {
        if (Build.VERSION.SDK_INT >= 30) {
            context.getSystemService(ActivityManager::class.java)
                .setProcessStateSummary(BuildConfig.VERSION_CODE.toString().toByteArray())
        }
    }

    // Then report every exit not reported yet, oldest first.
    fun report(context: Context, logger: io.opentelemetry.api.logs.Logger) {
        if (Build.VERSION.SDK_INT < 30) return
        val prefs = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
        val last = prefs.getLong("last", 0L)
        val exits = context.getSystemService(ActivityManager::class.java)
            .getHistoricalProcessExitReasons(context.packageName, 0, 0)
            .filter { it.timestamp > last }
            .sortedBy { it.timestamp }
        for (e in exits) {
            val reason = reasonName(e.reason)
            val crash = reason in setOf("crash", "crash_native", "anr", "initialization_failure")
            val attributes = Attributes.builder()
                .put("event.name", "app.exit")
                .put("app.exit.reason", reason)
                .put("app.exit.importance", e.importance.toLong())
                .put("error.group", "exit.$reason")
            e.processStateSummary?.let { attributes.put("app.exit.build", String(it)) }
            logger.logRecordBuilder()
                .setTimestamp(e.timestamp, TimeUnit.MILLISECONDS)
                .setSeverity(if (crash) Severity.ERROR else Severity.INFO)  // never FATAL: not this session's crash
                .setBody(if (crash) "process exited: $reason" else "process exited")
                .setAllAttributes(attributes.build())
                .emit()
        }
        exits.lastOrNull()?.let { prefs.edit().putLong("last", it.timestamp).apply() }
    }

    private fun reasonName(r: Int) = when (r) {
        ApplicationExitInfo.REASON_EXIT_SELF -> "exit_self"
        ApplicationExitInfo.REASON_SIGNALED -> "signaled"
        ApplicationExitInfo.REASON_LOW_MEMORY -> "low_memory"
        ApplicationExitInfo.REASON_CRASH -> "crash"
        ApplicationExitInfo.REASON_CRASH_NATIVE -> "crash_native"
        ApplicationExitInfo.REASON_ANR -> "anr"
        ApplicationExitInfo.REASON_INITIALIZATION_FAILURE -> "initialization_failure"
        ApplicationExitInfo.REASON_USER_REQUESTED -> "user_requested"
        ApplicationExitInfo.REASON_USER_STOPPED -> "user_stopped"
        else -> r.toString()   // forge reads the number too
    }
}
```

Log **every** exit, not only the failures: crash-free exits divides crashes by
all of them. An exit record is an exit of the process that exited, counted
for the build in `app.exit.build` (the reporting build when an exit predates
`recordBuild`); it never marks the reporting session crashed and is never an
error of the reporting build. Native crashes and ANRs are also ERROR issues,
grouped by `error.group` (`exit.anr`, `exit.crash_native`).

## Tier 2: release health per build

`app.build` is the `versionCode`, the build forge keys an app's health on:

```bash
forge obs builds prod --client corewake-android                    # per build: sessions, crash-free sessions and users, crashes
forge obs check prod --client corewake-android --build 412 --json  # PASS 0 / FAIL 1 / INCONCLUSIVE 2
```

`obs check --client` judges a build by its adoption over `--window` (default
7d): crash-free sessions against `crash_free_sessions_min` (0.99), crash-free
users against `crash_free_users_min` (off by default), and its rate against
the previous build's (`max_drop`, one point), set on the app's
`release_health = forge.ClientAppReleaseHealth {...}`. Fewer than
`min_sessions` (100) is INCONCLUSIVE `low_adoption`, which is **not final**:
a Play rollout takes days, so check again, or `--wait --timeout 24h`. Gate a
staged-rollout step in CI on its exit code. The exits above are judged
beside the sessions: crash-free exits against the same
`crash_free_sessions_min`, once a build has `min_sessions` of them, so native
crashes and ANRs the sessions never see still fail a build.

Record each build your CI uploads, for the release ledger:
`forge release record --env prod --version 1.4.0+412` (no `--image`;
`deploy/record`). Then `forge obs issues prod --platform android
--since-release 1.4.0+412` lists what that build introduced. Plain
`forge obs check` (no `--client`) judges a promotion by SERVER spans; for an
app it stays INCONCLUSIVE (`no_request_telemetry`).

## Tier 3: product events

```kotlin
logger.logRecordBuilder()
    .setSeverity(Severity.INFO)
    .setBody("workout logged")
    .setAllAttributes(Attributes.of(
        AttributeKey.stringKey("event.name"), "product.workout_logged",
        AttributeKey.stringKey("product.kind"), "strength"))
    .emit()
```

## What forge does not do for an app

No native (NDK) symbolication (a native crash counts as an exit and an
`exit.crash_native` issue, whatever its stack), and no proof that telemetry sent with
the app's publishable key came from your app (a public credential: rate
limits, the stamped identity and revocation bound it). Say so when quoting.
