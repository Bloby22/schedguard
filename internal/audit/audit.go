// Package audit simulates extracted schedules forward across
// daylight-saving transitions and reports what can go wrong: runs
// that fall into the spring-forward gap, runs in the repeated
// fall-back hour, overlap risk, catch-up behaviour after downtime,
// and UTC-vs-local intent mismatches.
//
// Scheduler behaviour in the gap/repeat is modelled from documented
// semantics, not verified against live schedulers; see the README
// "Semantics and assumptions" table.
package audit

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Bloby22/schedguard/internal/scan"
	"github.com/Bloby22/schedguard/internal/spec"
)

// Finding types. These strings are also the --fail-on vocabulary.
const (
	TypeDSTSkip    = "dst-skip"
	TypeDSTRepeat  = "dst-repeat"
	TypeOverlap    = "overlap"
	TypeCatchUp    = "catch-up"
	TypeUTCShift   = "utc-shift"
	TypeNoRuns     = "no-runs"
	TypeParseError = "parse-error"
)

// AllTypes lists every finding type, for --fail-on validation.
var AllTypes = []string{
	TypeDSTSkip, TypeDSTRepeat, TypeOverlap, TypeCatchUp,
	TypeUTCShift, TypeNoRuns, TypeParseError,
}

// Options controls a simulation run.
type Options struct {
	// DefaultTZ is the timezone assumed for schedules that do not
	// carry one of their own (and the "intended local time" that
	// GitHub Actions UTC schedules are compared against).
	DefaultTZ string
	From      time.Time
	Years     int
	// Duration is the assumed job runtime; zero means unknown, in
	// which case only very dense schedules are flagged.
	Duration time.Duration
}

// Finding is one reported problem or observation.
type Finding struct {
	Type       string   `json:"type"`
	Severity   string   `json:"severity"` // high, warning, info
	File       string   `json:"file"`
	Line       int      `json:"line"`
	Scheduler  string   `json:"scheduler"`
	Expression string   `json:"expression"`
	Timezone   string   `json:"timezone"`
	Count      int      `json:"count,omitempty"` // total occurrences in window
	Dates      []string `json:"dates,omitempty"` // first few problematic instants
	Detail     string   `json:"detail"`
	Suggestion string   `json:"suggestion"`
}

// ScheduleReport is a schedule plus how it was interpreted.
type ScheduleReport struct {
	scan.Schedule
	EffectiveTimezone string `json:"effectiveTimezone"`
	TimezoneSource    string `json:"timezoneSource"`
	RunsInWindow      int    `json:"runsInWindow"`
	Note              string `json:"note,omitempty"`
}

// Report is the full result of auditing a set of schedules.
type Report struct {
	Schedules []ScheduleReport `json:"schedules"`
	Findings  []Finding        `json:"findings"`
}

const maxDatesListed = 6

// Audit simulates every schedule and returns the combined report.
func Audit(schedules []scan.Schedule, opts Options) (*Report, error) {
	if opts.Years <= 0 {
		opts.Years = 2
	}
	if opts.DefaultTZ == "" {
		opts.DefaultTZ = "UTC"
	}
	defaultLoc, err := time.LoadLocation(opts.DefaultTZ)
	if err != nil {
		return nil, fmt.Errorf("unknown timezone %q: %w", opts.DefaultTZ, err)
	}
	report := &Report{Schedules: []ScheduleReport{}, Findings: []Finding{}}
	for _, s := range schedules {
		sr, findings := auditOne(s, opts, defaultLoc)
		report.Schedules = append(report.Schedules, sr)
		report.Findings = append(report.Findings, findings...)
	}
	sort.SliceStable(report.Findings, func(i, j int) bool {
		if report.Findings[i].File != report.Findings[j].File {
			return report.Findings[i].File < report.Findings[j].File
		}
		if report.Findings[i].Line != report.Findings[j].Line {
			return report.Findings[i].Line < report.Findings[j].Line
		}
		return severityRank(report.Findings[i].Severity) > severityRank(report.Findings[j].Severity)
	})
	return report, nil
}

func severityRank(s string) int {
	switch s {
	case "high":
		return 3
	case "warning":
		return 2
	default:
		return 1
	}
}

func auditOne(s scan.Schedule, opts Options, defaultLoc *time.Location) (ScheduleReport, []Finding) {
	sr := ScheduleReport{Schedule: s}
	base := Finding{
		File: s.File, Line: s.Line, Scheduler: string(s.Scheduler),
		Expression: s.Expression,
	}

	// Parse the expression according to its scheduler's dialect.
	var sp *spec.Spec
	var err error
	explicitTZ := s.Timezone
	if s.Scheduler == scan.Systemd {
		var tz string
		sp, tz, err = spec.ParseSystemd(s.Expression)
		if tz != "" {
			explicitTZ = tz
		}
	} else {
		sp, err = spec.ParseCron(s.Expression)
	}
	if err != nil {
		sr.EffectiveTimezone = opts.DefaultTZ
		sr.TimezoneSource = "default (--tz)"
		f := base
		f.Type, f.Severity = TypeParseError, "warning"
		f.Timezone = opts.DefaultTZ
		f.Detail = fmt.Sprintf("could not parse schedule: %v", err)
		f.Suggestion = "fix the expression, or check whether it uses syntax schedguard does not model yet (see README limitations)"
		return sr, []Finding{f}
	}
	sr.Note = sp.Note

	// Resolve the effective timezone and where it came from.
	loc, tzName, tzSource := resolveTZ(s, explicitTZ, opts, defaultLoc)
	sr.EffectiveTimezone = tzName
	sr.TimezoneSource = tzSource
	base.Timezone = tzName

	sim := simulate(sp, loc, opts.From, opts.Years)
	sr.RunsInWindow = sim.runs

	var findings []Finding
	add := func(f Finding) { findings = append(findings, f) }

	if sim.runs == 0 && len(sim.skipped) == 0 {
		f := base
		f.Type, f.Severity = TypeNoRuns, "info"
		f.Detail = fmt.Sprintf("no runs at all in the %d-year simulation window starting %s; the date may be impossible (e.g. 30 February) or entirely in the past",
			opts.Years, opts.From.Format("2006-01-02"))
		f.Suggestion = "check the day/month fields; if the job is meant to run, fix the expression"
		add(f)
	}

	// Frequent schedules (every few minutes) pass through the gap and
	// the repeated hour as a matter of course; that is usually
	// harmless, so report it as info instead of warning.
	dstSeverity := "warning"
	if sim.minInterval > 0 && sim.minInterval <= 15*time.Minute {
		dstSeverity = "info"
	}

	if len(sim.skipped) > 0 {
		f := base
		f.Type, f.Severity = TypeDSTSkip, dstSeverity
		f.Count = len(sim.skipped)
		f.Dates = firstDates(sim.skipped)
		f.Detail = fmt.Sprintf("%d run(s) fall into the spring-forward gap in %s: the local time does not exist on those days. %s",
			len(sim.skipped), tzName, skipBehaviour(s.Scheduler))
		f.Suggestion = "move the job outside the 01:00-03:59 local window, schedule in UTC, or make the job idempotent and able to run late; derive an idempotency key from the scheduled instant, not from wall-clock time"
		add(f)
	}

	if len(sim.repeated) > 0 {
		f := base
		f.Type, f.Severity = TypeDSTRepeat, dstSeverity
		f.Count = len(sim.repeated)
		f.Dates = firstDates(sim.repeated)
		f.Detail = fmt.Sprintf("%d run(s) fall into the repeated fall-back hour in %s: the local time occurs twice on those days. %s",
			len(sim.repeated), tzName, repeatBehaviour(s.Scheduler))
		f.Suggestion = "move the job outside the 01:00-03:59 local window, schedule in UTC, or guard with an idempotency key derived from the scheduled instant so a second run is a no-op"
		add(f)
	}

	// Overlap risk.
	if sim.minInterval > 0 {
		switch {
		case opts.Duration > 0 && sim.minInterval < opts.Duration:
			f := base
			f.Type, f.Severity = TypeOverlap, "high"
			f.Detail = fmt.Sprintf("shortest interval between runs is %s, shorter than the assumed job duration %s: runs will overlap unless the scheduler serialises them",
				sim.minInterval, opts.Duration)
			f.Suggestion = "add locking / concurrencyPolicy: Forbid / a systemd service that cannot run twice, or lengthen the interval"
			add(f)
		case opts.Duration == 0 && sim.minInterval <= 5*time.Minute:
			f := base
			f.Type, f.Severity = TypeOverlap, "info"
			f.Detail = fmt.Sprintf("dense schedule: runs as often as every %s; if a run ever takes longer than that, runs overlap (pass --duration to check against a known runtime)",
				sim.minInterval)
			f.Suggestion = "make the job safe to overlap, or add locking / concurrencyPolicy: Forbid"
			add(f)
		}
	}

	findings = append(findings, policyFindings(s, base, opts, defaultLoc, sp)...)
	return sr, findings
}

func resolveTZ(s scan.Schedule, explicitTZ string, opts Options, defaultLoc *time.Location) (*time.Location, string, string) {
	switch s.Scheduler {
	case scan.GitHubActions:
		// GitHub Actions cron is always UTC; there is no timezone
		// field. This is the one scheduler where the file cannot
		// override the zone.
		return time.UTC, "UTC", "GitHub Actions always schedules in UTC"
	case scan.Kubernetes, scan.ArgoWorkflows:
		if explicitTZ != "" {
			if loc, err := time.LoadLocation(explicitTZ); err == nil {
				return loc, explicitTZ, "spec.timeZone in the manifest"
			}
		}
		return time.UTC, "UTC", "assumed: no spec.timeZone, so the controller timezone applies (modelled as UTC)"
	default:
		if explicitTZ != "" {
			if loc, err := time.LoadLocation(explicitTZ); err == nil {
				return loc, explicitTZ, "timezone set in the file"
			}
		}
		return defaultLoc, opts.DefaultTZ, "default (--tz)"
	}
}

// policyFindings covers catch-up / concurrency / UTC-intent notes that
// come from scheduler metadata rather than from the calendar itself.
func policyFindings(s scan.Schedule, base Finding, opts Options, defaultLoc *time.Location, sp *spec.Spec) []Finding {
	var out []Finding
	switch s.Scheduler {
	case scan.Systemd:
		f := base
		f.Type = TypeCatchUp
		if strings.EqualFold(s.Metadata["Persistent"], "true") {
			f.Severity = "info"
			f.Detail = "Persistent=true: if the machine is off or suspended when the timer elapses, the service runs once immediately at next boot/resume (missed runs are coalesced into one catch-up run, possibly long after the scheduled time)"
			f.Suggestion = "make the job check which period it is actually processing instead of assuming it runs at the scheduled time; an idempotency key from the scheduled instant helps"
		} else {
			f.Severity = "info"
			f.Detail = "no Persistent=true: runs missed while the machine is off or suspended are lost, with no catch-up at boot"
			f.Suggestion = "add Persistent=true if a missed run must be caught up, or accept and document that runs can be skipped"
		}
		out = append(out, f)
	case scan.Kubernetes, scan.ArgoWorkflows:
		policy, hasPolicy := s.Metadata["concurrencyPolicy"]
		deadline, hasDeadline := s.Metadata["startingDeadlineSeconds"]
		if hasPolicy || hasDeadline {
			f := base
			f.Type, f.Severity = TypeCatchUp, "info"
			var parts []string
			if hasPolicy {
				switch policy {
				case "Forbid":
					parts = append(parts, "concurrencyPolicy=Forbid: a run is skipped (not queued) if the previous job is still running")
				case "Replace":
					parts = append(parts, "concurrencyPolicy=Replace: a still-running previous job is killed when the next run starts")
				case "Allow":
					parts = append(parts, "concurrencyPolicy=Allow: overlapping runs are permitted")
				default:
					parts = append(parts, "concurrencyPolicy="+policy)
				}
			}
			if hasDeadline {
				parts = append(parts, fmt.Sprintf("startingDeadlineSeconds=%s: a run missed by more than that (controller downtime, DST gap) is skipped instead of started late", deadline))
			}
			f.Detail = strings.Join(parts, "; ")
			f.Suggestion = "confirm this matches what the job can tolerate after downtime or a long previous run"
			out = append(out, f)
		}
	case scan.GitHubActions:
		if opts.DefaultTZ != "UTC" && defaultLoc != time.UTC {
			if detail, ok := utcShiftDetail(sp, opts, defaultLoc); ok {
				f := base
				f.Type, f.Severity = TypeUTCShift, "info"
				f.Detail = detail
				f.Suggestion = "if the intent is a fixed local time, GitHub Actions cannot express it: either accept the seasonal shift, or gate the job on the local hour inside the workflow; if the intent is UTC, this is fine"
				out = append(out, f)
			}
		}
	}
	return out
}

// utcShiftDetail shows what a UTC schedule means in the intended local
// timezone in winter vs summer, if the local wall time differs.
func utcShiftDetail(sp *spec.Spec, opts Options, local *time.Location) (string, bool) {
	sample := func(month time.Month) (string, bool) {
		// Find the first run in the given month of the start year.
		year := opts.From.Year()
		for day := 1; day <= 28; day++ {
			wd := int(time.Date(year, month, day, 12, 0, 0, 0, time.UTC).Weekday())
			if !sp.MatchDate(year, int(month), day, wd) {
				continue
			}
			t := time.Date(year, month, day, sp.Hours[0], sp.Minutes[0], 0, 0, time.UTC)
			return t.In(local).Format("15:04 MST"), true
		}
		return "", false
	}
	winter, okW := sample(time.January)
	summer, okS := sample(time.July)
	if !okW || !okS || winter == summer {
		return "", false
	}
	return fmt.Sprintf("GitHub Actions schedules in UTC, so in %s this job runs at %s in winter but %s in summer; it never skips or repeats for DST, but its local time shifts by an hour",
		opts.DefaultTZ, winter, summer), true
}

func skipBehaviour(s scan.Scheduler) string {
	switch s {
	case scan.Cron:
		return "Modelled cronie/Vixie behaviour: the job runs shortly after the clock jumps forward, so it is late rather than lost (implementations differ; verify on your cron)."
	case scan.Systemd:
		return "Modelled systemd behaviour: the timer elapses at the first valid time after the gap, so the job runs late (verify against your systemd version)."
	case scan.Kubernetes, scan.ArgoWorkflows:
		return "Modelled Kubernetes behaviour: no job is created for the nonexistent time that day; the next run is the next matching day."
	case scan.Quartz:
		return "Modelled Quartz/Spring behaviour: the trigger fires after the gap or is skipped to the next day depending on misfire policy (verify your configuration)."
	default:
		return "The run is skipped or delayed depending on the scheduler."
	}
}

func repeatBehaviour(s scan.Scheduler) string {
	switch s {
	case scan.Cron:
		return "Modelled cronie/Vixie behaviour: the job runs once, in the first pass through the repeated hour (implementations differ; verify on your cron)."
	case scan.Systemd:
		return "Modelled systemd behaviour: the timer elapses once for the repeated wall-clock time."
	case scan.Kubernetes, scan.ArgoWorkflows:
		return "Modelled Kubernetes behaviour: one job is created; which of the two passes it lands in depends on the controller."
	case scan.Quartz:
		return "Modelled Quartz/Spring behaviour: the trigger may fire in both passes unless the misfire/idempotency handling prevents it (verify your configuration)."
	default:
		return "The job may run once or twice depending on the scheduler."
	}
}

// --- simulation -----------------------------------------------------------

type simulation struct {
	runs        int
	skipped     []string // wall times that do not exist
	repeated    []string // wall times that occur twice
	minInterval time.Duration
}

// simulate enumerates intended wall-clock runs day by day and
// classifies each against the timezone's transitions.
func simulate(sp *spec.Spec, loc *time.Location, from time.Time, years int) simulation {
	var sim simulation
	until := from.AddDate(years, 0, 0)
	start := from.In(loc).AddDate(0, 0, -1)
	end := until.In(loc).AddDate(0, 0, 1)
	offsetsByDate := map[string][]int{}
	var prev time.Time
	for day := time.Date(start.Year(), start.Month(), start.Day(), 12, 0, 0, 0, loc); !day.After(end); day = day.AddDate(0, 0, 1) {
		y, m, d := day.Date()
		if !sp.MatchDate(y, int(m), d, int(day.Weekday())) {
			continue
		}
		for _, hour := range sp.Hours {
			for _, minute := range sp.Minutes {
				instants := wallInstants(loc, y, m, d, hour, minute, offsetsByDate)
				wall := fmt.Sprintf("%04d-%02d-%02d %02d:%02d %s", y, int(m), d, hour, minute, loc)
				if len(instants) == 0 {
					// Nonexistent wall time: include it when its
					// calendar day (sampled at local noon) falls
					// inside the simulation window.
					if day.Before(from) || !day.Before(until) {
						continue
					}
					sim.skipped = append(sim.skipped, wall+" (does not exist)")
					continue
				}
				first := instants[0]
				if first.Before(from) || !first.Before(until) {
					continue
				}
				sim.runs++
				if len(instants) > 1 {
					sim.repeated = append(sim.repeated, fmt.Sprintf("%s (occurs twice: %s and %s)",
						wall,
						instants[0].In(loc).Format("15:04 MST"),
						instants[1].In(loc).Format("15:04 MST")))
				}
				if !prev.IsZero() {
					if gap := first.Sub(prev); gap > 0 && (sim.minInterval == 0 || gap < sim.minInterval) {
						sim.minInterval = gap
					}
				}
				prev = first
			}
		}
	}
	return sim
}

// wallInstants returns the UTC instants whose local wall-clock time in
// loc is exactly y-m-d hour:minute: zero for a spring-forward gap, one
// normally, two for a fall-back repeat. It works by trying every UTC
// offset the zone uses around that date and round-tripping.
func wallInstants(loc *time.Location, y int, m time.Month, d, hour, minute int, cache map[string][]int) []time.Time {
	key := fmt.Sprintf("%s/%04d-%02d-%02d", loc, y, int(m), d)
	offsets, ok := cache[key]
	if !ok {
		seen := map[int]bool{}
		base := time.Date(y, m, d, 12, 0, 0, 0, time.UTC)
		for delta := -48; delta <= 48; delta += 3 {
			_, off := base.Add(time.Duration(delta) * time.Hour).In(loc).Zone()
			if !seen[off] {
				seen[off] = true
				offsets = append(offsets, off)
			}
		}
		cache[key] = offsets
	}
	wallAsUTC := time.Date(y, m, d, hour, minute, 0, 0, time.UTC)
	var out []time.Time
	for _, off := range offsets {
		candidate := wallAsUTC.Add(-time.Duration(off) * time.Second)
		local := candidate.In(loc)
		ly, lm, ld := local.Date()
		if ly == y && lm == m && ld == d && local.Hour() == hour && local.Minute() == minute {
			out = append(out, candidate)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}

func firstDates(dates []string) []string {
	if len(dates) <= maxDatesListed {
		return dates
	}
	return dates[:maxDatesListed]
}
