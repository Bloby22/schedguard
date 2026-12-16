package audit

import (
	"strings"
	"testing"
	"time"

	"github.com/Bloby22/schedguard/internal/scan"
)

// Europe/Prague 2026: clocks jump 02:00 -> 03:00 on 2026-03-29, and
// fall back 03:00 -> 02:00 on 2026-10-25. A daily 02:30 job therefore
// has one nonexistent and one repeated run per year.
var from2026 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func runAudit(t *testing.T, s scan.Schedule, opts Options) (*Report, []Finding) {
	t.Helper()
	if opts.From.IsZero() {
		opts.From = from2026
	}
	if opts.Years == 0 {
		opts.Years = 2
	}
	if opts.DefaultTZ == "" {
		opts.DefaultTZ = "Europe/Prague"
	}
	report, err := Audit([]scan.Schedule{s}, opts)
	if err != nil {
		t.Fatal(err)
	}
	return report, report.Findings
}

func findingsOfType(findings []Finding, typ string) []Finding {
	var out []Finding
	for _, f := range findings {
		if f.Type == typ {
			out = append(out, f)
		}
	}
	return out
}

func TestCronDSTSkipAndRepeatPrague(t *testing.T) {
	_, findings := runAudit(t, scan.Schedule{
		File: "crontab", Line: 1, Scheduler: scan.Cron,
		Expression: "30 2 * * *", Timezone: "Europe/Prague",
	}, Options{})

	skips := findingsOfType(findings, TypeDSTSkip)
	if len(skips) != 1 {
		t.Fatalf("want 1 dst-skip finding, got %v", findings)
	}
	if skips[0].Count != 2 { // 2026 and 2027 spring forwards
		t.Errorf("dst-skip count = %d, want 2", skips[0].Count)
	}
	if !strings.Contains(strings.Join(skips[0].Dates, " "), "2026-03-29 02:30") {
		t.Errorf("dst-skip dates = %v, want 2026-03-29 02:30", skips[0].Dates)
	}

	repeats := findingsOfType(findings, TypeDSTRepeat)
	if len(repeats) != 1 {
		t.Fatalf("want 1 dst-repeat finding, got %v", findings)
	}
	if repeats[0].Count != 2 {
		t.Errorf("dst-repeat count = %d, want 2", repeats[0].Count)
	}
	if !strings.Contains(strings.Join(repeats[0].Dates, " "), "2026-10-25 02:30") {
		t.Errorf("dst-repeat dates = %v, want 2026-10-25 02:30", repeats[0].Dates)
	}
}

func TestSafeHourHasNoDSTFindings(t *testing.T) {
	_, findings := runAudit(t, scan.Schedule{
		File: "crontab", Line: 1, Scheduler: scan.Cron,
		Expression: "30 4 * * *", Timezone: "Europe/Prague",
	}, Options{})
	if len(findingsOfType(findings, TypeDSTSkip)) != 0 ||
		len(findingsOfType(findings, TypeDSTRepeat)) != 0 {
		t.Fatalf("04:30 must be DST-safe, got %v", findings)
	}
}

func TestGitHubActionsUTCNoDSTButShift(t *testing.T) {
	report, findings := runAudit(t, scan.Schedule{
		File: ".github/workflows/nightly.yml", Line: 5,
		Scheduler: scan.GitHubActions, Expression: "30 2 * * *",
	}, Options{})
	if report.Schedules[0].EffectiveTimezone != "UTC" {
		t.Fatalf("GitHub Actions must be UTC, got %s", report.Schedules[0].EffectiveTimezone)
	}
	if len(findingsOfType(findings, TypeDSTSkip)) != 0 ||
		len(findingsOfType(findings, TypeDSTRepeat)) != 0 {
		t.Fatalf("UTC schedule cannot skip/repeat: %v", findings)
	}
	shifts := findingsOfType(findings, TypeUTCShift)
	if len(shifts) != 1 {
		t.Fatalf("want utc-shift finding vs Europe/Prague, got %v", findings)
	}
	// 02:30 UTC = 03:30 CET in winter, 04:30 CEST in summer.
	if !strings.Contains(shifts[0].Detail, "03:30") ||
		!strings.Contains(shifts[0].Detail, "04:30") {
		t.Errorf("utc-shift detail = %q", shifts[0].Detail)
	}
}

func TestGitHubActionsNoShiftWhenDefaultUTC(t *testing.T) {
	_, findings := runAudit(t, scan.Schedule{
		File: "w.yml", Line: 1, Scheduler: scan.GitHubActions,
		Expression: "30 2 * * *",
	}, Options{DefaultTZ: "UTC"})
	if len(findings) != 0 {
		t.Fatalf("no findings expected, got %v", findings)
	}
}

func TestSystemdPersistentCatchUp(t *testing.T) {
	_, findings := runAudit(t, scan.Schedule{
		File: "backup.timer", Line: 4, Scheduler: scan.Systemd,
		Expression: "*-*-* 02:30:00",
		Metadata:   map[string]string{"Persistent": "true"},
	}, Options{})
	catchUp := findingsOfType(findings, TypeCatchUp)
	if len(catchUp) != 1 || !strings.Contains(catchUp[0].Detail, "Persistent=true") {
		t.Fatalf("want Persistent catch-up finding, got %v", findings)
	}
	// systemd timers are local time: DST findings apply too.
	if len(findingsOfType(findings, TypeDSTSkip)) != 1 {
		t.Fatalf("systemd 02:30 local must flag dst-skip: %v", findings)
	}
}

func TestSystemdWithoutPersistent(t *testing.T) {
	_, findings := runAudit(t, scan.Schedule{
		File: "backup.timer", Line: 4, Scheduler: scan.Systemd,
		Expression: "*-*-* 04:30:00",
	}, Options{})
	catchUp := findingsOfType(findings, TypeCatchUp)
	if len(catchUp) != 1 || !strings.Contains(catchUp[0].Detail, "lost") {
		t.Fatalf("want no-catch-up finding, got %v", findings)
	}
}

func TestKubernetesTimezone(t *testing.T) {
	// With spec.timeZone the DST hazard is real.
	report, findings := runAudit(t, scan.Schedule{
		File: "job.yaml", Line: 6, Scheduler: scan.Kubernetes,
		Expression: "30 2 * * *", Timezone: "Europe/Prague",
		Metadata: map[string]string{
			"concurrencyPolicy":       "Forbid",
			"startingDeadlineSeconds": "600",
		},
	}, Options{})
	if report.Schedules[0].EffectiveTimezone != "Europe/Prague" {
		t.Fatalf("k8s timezone = %s", report.Schedules[0].EffectiveTimezone)
	}
	if len(findingsOfType(findings, TypeDSTSkip)) != 1 ||
		len(findingsOfType(findings, TypeDSTRepeat)) != 1 {
		t.Fatalf("k8s in Prague must flag DST: %v", findings)
	}
	catchUp := findingsOfType(findings, TypeCatchUp)
	if len(catchUp) != 1 ||
		!strings.Contains(catchUp[0].Detail, "Forbid") ||
		!strings.Contains(catchUp[0].Detail, "startingDeadlineSeconds=600") {
		t.Fatalf("want k8s policy finding, got %v", findings)
	}

	// Without spec.timeZone it is modelled as UTC: no DST findings.
	report, findings = runAudit(t, scan.Schedule{
		File: "job.yaml", Line: 6, Scheduler: scan.Kubernetes,
		Expression: "30 2 * * *",
	}, Options{})
	if report.Schedules[0].EffectiveTimezone != "UTC" {
		t.Fatalf("k8s without timeZone modelled as UTC, got %s", report.Schedules[0].EffectiveTimezone)
	}
	if len(findingsOfType(findings, TypeDSTSkip)) != 0 {
		t.Fatalf("UTC k8s schedule must not flag dst-skip: %v", findings)
	}
}

func TestOverlapWithDuration(t *testing.T) {
	_, findings := runAudit(t, scan.Schedule{
		File: "crontab", Line: 1, Scheduler: scan.Cron,
		Expression: "0 * * * *", Timezone: "UTC",
	}, Options{Duration: 90 * time.Minute})
	overlaps := findingsOfType(findings, TypeOverlap)
	if len(overlaps) != 1 || overlaps[0].Severity != "high" {
		t.Fatalf("hourly job with 90m duration must flag high overlap: %v", findings)
	}
}

func TestDenseScheduleFlaggedWithoutDuration(t *testing.T) {
	_, findings := runAudit(t, scan.Schedule{
		File: "crontab", Line: 1, Scheduler: scan.Cron,
		Expression: "*/5 * * * *", Timezone: "UTC",
	}, Options{})
	overlaps := findingsOfType(findings, TypeOverlap)
	if len(overlaps) != 1 || overlaps[0].Severity != "info" {
		t.Fatalf("*/5 must flag info overlap: %v", findings)
	}
}

func TestParseErrorFinding(t *testing.T) {
	_, findings := runAudit(t, scan.Schedule{
		File: "crontab", Line: 1, Scheduler: scan.Cron,
		Expression: "99 2 * * *",
	}, Options{})
	if len(findingsOfType(findings, TypeParseError)) != 1 {
		t.Fatalf("want parse-error, got %v", findings)
	}
}

func TestImpossibleDateNoRuns(t *testing.T) {
	_, findings := runAudit(t, scan.Schedule{
		File: "crontab", Line: 1, Scheduler: scan.Cron,
		Expression: "0 0 30 2 *", Timezone: "UTC",
	}, Options{})
	if len(findingsOfType(findings, TypeNoRuns)) != 1 {
		t.Fatalf("30 February must flag no-runs, got %v", findings)
	}
}

func TestUnknownTimezoneError(t *testing.T) {
	_, err := Audit(nil, Options{DefaultTZ: "Mars/Olympus", From: from2026, Years: 1})
	if err == nil {
		t.Fatal("unknown timezone must error")
	}
}
