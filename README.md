# schedguard

**Audit every schedule in a repository for daylight-saving and overlap hazards — before the clocks change, not after the 02:30 job silently does something weird.**

The same `30 2 * * *` means different things in different schedulers:

- In a crontab in `Europe/Prague`, 02:30 **does not exist** on 2026-03-29 (spring forward) and happens **twice** on 2026-10-25 (fall back).
- In GitHub Actions it always means 02:30 **UTC**, so the local time shifts by an hour twice a year.
- In Kubernetes it depends on `spec.timeZone`; without one, the controller's timezone decides.
- In a systemd timer it is local time again, and `Persistent=true` decides whether a missed run catches up at boot.

schedguard scans a whole repository, finds all of these at once, simulates each schedule forward (2 years by default) in its own timezone, and reports what will actually happen on transition days — with file and line, the exact problematic dates, and a suggested fix.

## Quick start

```sh
go build -o schedguard ./cmd/schedguard

# Scan the current repository, assuming Europe/Prague local time
./schedguard scan . --tz Europe/Prague

# JSON for tooling, fail CI on overlap risk too
./schedguard scan . --tz Europe/Prague --format json --fail-on dst-skip,dst-repeat,overlap

# Check overlap against a known job runtime
./schedguard scan . --tz Europe/Prague --duration 90m
```

Exit codes: `0` = no failing findings, `1` = findings matched `--fail-on`, `2` = usage or scan error. By default `--fail-on` is `dst-skip,dst-repeat` at warning severity or above; an explicit `--fail-on` list also counts info-severity findings. `--fail-on ""` never fails.

## Example

The [`examples/`](examples/) directory contains one schedule of each kind, all nominally "02:30 daily":

```console
$ schedguard scan examples --tz Europe/Prague --from 2026-01-01
schedguard scan of examples
simulating 2 year(s) from 2026-01-01, default timezone Europe/Prague

Schedules found: 6
  .github/workflows/nightly.yml:5  [github-actions]  "30 2 * * *"  tz=UTC (GitHub Actions always schedules in UTC), 730 run(s) in window
  cron/crontab:3  [cron]  "30 2 * * *"  tz=Europe/Prague (timezone set in the file), 728 run(s) in window
  ...
  k8s/report-cronjob.yaml:6  [kubernetes]  "30 2 * * *"  tz=Europe/Prague (spec.timeZone in the manifest), 728 run(s) in window
  systemd/backup.timer:5  [systemd]  "*-*-* 02:30:00"  tz=Europe/Prague (default (--tz)), 728 run(s) in window

Findings: 12 (catch-up=2, dst-repeat=4, dst-skip=4, overlap=1, utc-shift=1)

[WARNING] dst-skip  cron/crontab:3  [cron] "30 2 * * *" tz=Europe/Prague
  2 run(s) fall into the spring-forward gap in Europe/Prague: the local time
  does not exist on those days. Modelled cronie/Vixie behaviour: the job runs
  shortly after the clock jumps forward, so it is late rather than lost
  (implementations differ; verify on your cron).
    - 2026-03-29 02:30 Europe/Prague (does not exist)
    - 2027-03-28 02:30 Europe/Prague (does not exist)
  fix: move the job outside the 01:00-03:59 local window, schedule in UTC,
  or make the job idempotent and able to run late; derive an idempotency
  key from the scheduled instant, not from wall-clock time

[INFO] utc-shift  .github/workflows/nightly.yml:5  [github-actions] "30 2 * * *" tz=UTC
  GitHub Actions schedules in UTC, so in Europe/Prague this job runs at
  03:30 CET in winter but 04:30 CEST in summer; it never skips or repeats
  for DST, but its local time shifts by an hour
  ...
```

Note the run counts: the UTC schedule runs 730 times in two years, the Prague ones 728 — the two spring-forward days have no 02:30.

## What it finds

| Finding | Meaning |
|---|---|
| `dst-skip` | A run falls into the spring-forward gap; that local time does not exist that day. |
| `dst-repeat` | A run falls into the repeated fall-back hour; that local time occurs twice. |
| `overlap` | Shortest interval between runs is shorter than `--duration`, or (without `--duration`) the schedule is dense (≤ 5 min). |
| `catch-up` | Downtime behaviour from metadata: systemd `Persistent=`, Kubernetes `concurrencyPolicy` / `startingDeadlineSeconds`. |
| `utc-shift` | A GitHub Actions (UTC) schedule whose local time in `--tz` shifts seasonally. |
| `no-runs` | The schedule never fires in the window (e.g. `0 0 30 2 *`, 30 February). |
| `parse-error` | An expression schedguard cannot parse or does not model yet. |

Frequent schedules (every ≤ 15 minutes) get `dst-skip`/`dst-repeat` at info severity: passing through the gap is normal for them.

## Supported schedulers

| Scheduler | Where schedguard looks | Timezone |
|---|---|---|
| GitHub Actions | `.github/workflows/*.yml` `cron:` | Always UTC |
| Kubernetes CronJob | YAML `kind: CronJob`, `schedule:` | `spec.timeZone`, else modelled as UTC (controller timezone) |
| Argo CronWorkflow | YAML `kind: CronWorkflow`, `schedule:` | Same as Kubernetes |
| systemd timers | `*.timer`, `OnCalendar=` (+ `Persistent=`) | Suffix in the expression, else `--tz` |
| crontab | `crontab`, `*.cron`, `cron.d/*` | `TZ=`/`CRON_TZ=` in the file, else `--tz` |
| Quartz / Spring | `@Scheduled(cron = "...")` in Java/Kotlin/Scala, `cronExpression` in properties/YAML | `--tz` |

Cron syntax: 5 fields with `*`, `*/n`, ranges, lists, month/weekday names, `@daily`-style shortcuts, and Quartz/Spring 6–7 fields (`?` supported, seconds ignored for simulation). The classic day-of-month/day-of-week OR rule is implemented.

systemd `OnCalendar` subset: `daily`/`weekly`/`monthly`/`yearly`/`hourly`/`minutely`, weekday lists and ranges (`Mon..Fri`), dates (`*-*-*`, `*-MM-DD`, `YYYY-MM-DD`, with lists and `*/n`), times (`HH:MM[:SS]`, `*:MM`), and an optional timezone suffix. Anything outside the subset is reported as a `parse-error`, never silently misread.

## Semantics and assumptions

**Honesty first:** the calendar maths (which local times exist, repeat, or vanish, in which timezone, on which dates) is exact — it is computed from the IANA timezone database via Go's `time` package and round-trip checked. What each scheduler *does* about a nonexistent or repeated time is **modelled from documented behaviour, not verified against live schedulers**. Treat the per-scheduler notes as "check this on your system", not as guarantees.

| Scheduler | Spring-forward gap (modelled) | Fall-back repeat (modelled) | Downtime |
|---|---|---|---|
| cron (cronie/Vixie-like) | Job runs shortly after the jump — late, not lost. Implementations differ. | Runs once, first pass. | Missed runs are lost. |
| GitHub Actions | Never happens (UTC). Local time shifts instead. | Never happens (UTC). | Runs can be delayed or dropped under load; only the default branch is scheduled. |
| Kubernetes CronJob | No job created that day. | One job; which pass depends on the controller. | `startingDeadlineSeconds` bounds how late a missed run may start; `concurrencyPolicy` decides overlap. |
| systemd timer | Elapses at the first valid time after the gap. | Elapses once. | `Persistent=true`: one coalesced catch-up run at boot/resume. Without it, missed runs are lost. |
| Quartz / Spring | Depends on misfire policy. | May fire in both passes. | Depends on misfire policy. |

The suggested fix is usually one of: move the job out of the 01:00–03:59 local window, schedule in UTC, or make the job idempotent with a key derived from the *scheduled instant* (not wall-clock time, which is exactly the thing that breaks).

## Usage

```
schedguard scan [path] [flags]
schedguard version
schedguard --help

Flags for scan:
  --tz <zone>        timezone assumed for schedules without their own,
                     and the intended local time for UTC schedules
                     (default "UTC", e.g. --tz Europe/Prague)
  --years <n>        years to simulate forward, 1-10 (default 2)
  --from <date>      simulation start, YYYY-MM-DD or RFC3339 (default now)
  --duration <dur>   assumed job runtime for overlap checks,
                     e.g. 90m, 2h, or bare minutes (default: unknown)
  --format <fmt>     text or json (default text)
  --fail-on <list>   comma-separated finding types that make the exit
                     code 1 (default "dst-skip,dst-repeat")
```

Flags may come before or after the path, as `--tz Europe/Prague` or `--tz=Europe/Prague`.

### In CI

```yaml
- name: Audit schedules for DST hazards
  run: |
    go run github.com/Bloby22/schedguard/cmd/schedguard@latest scan . --tz Europe/Prague
```

(Or build the binary in an earlier step; schedguard has no dependencies beyond the Go standard library.)

## Limitations

- **Line-based scanning, not full YAML parsing.** It understands the slice of YAML that carries schedules. Exotic YAML (anchors producing the schedule, multi-line strings, templating such as Helm `{{ }}`) will be missed or reported as `parse-error`. Metadata is attached per YAML document, so several CronJobs in one document share metadata.
- **Modelled, not verified, scheduler behaviour** — see the table above.
- Minute granularity: Quartz/Spring seconds are ignored, so a job at `02:30:45` is simulated as 02:30.
- `*/n` in day-of-month/day-of-week counts as restricted for the OR rule; some cron dialects treat it as a star there.
- Overlap uses one assumed duration for all jobs (`--duration`); per-job durations are not read from anywhere.
- GitLab CI schedules, Nomad, Airflow, and cloud schedulers (EventBridge, Cloud Scheduler) are not scanned yet.

## Roadmap

- Per-job duration hints (e.g. a `schedguard: duration=90m` comment) for precise overlap checks.
- More schedulers: GitLab schedules via API export, Nomad periodic jobs, AWS EventBridge, GCP Cloud Scheduler.
- `--fix` suggestions as patches for the mechanical cases (move out of the danger window, add `timeZone`).
- SARIF output for code-scanning dashboards.
- Verify modelled semantics against real cronie/systemd/Kubernetes in a test harness and publish the results.

## Development

```sh
go build ./...
go vet ./...
go test ./...
```

Standard library only; no third-party dependencies.

## License

MIT — see [LICENSE](LICENSE).
