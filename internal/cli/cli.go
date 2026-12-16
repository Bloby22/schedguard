// Package cli implements the schedguard command line.
package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Bloby22/schedguard/internal/audit"
	"github.com/Bloby22/schedguard/internal/scan"
)

// Version is the schedguard version string.
const Version = "0.1.0"

const usage = `schedguard - audit every schedule in a repo for DST and overlap hazards

Usage:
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
                     code 1 (default "dst-skip,dst-repeat";
                     types: dst-skip,dst-repeat,overlap,catch-up,
                     utc-shift,no-runs,parse-error)

Exit codes: 0 = no fail-on findings, 1 = fail-on findings present,
2 = usage or scan error.
`

type options struct {
	path     string
	tz       string
	years    int
	from     time.Time
	duration time.Duration
	format   string
	failOn   map[string]bool
	// failOnExplicit records whether --fail-on was given; the
	// default gate ignores info-severity findings, an explicit
	// --fail-on list counts them.
	failOnExplicit bool
}

// Run executes the CLI and returns the process exit code.
func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "--help", "-h", "help":
		fmt.Fprint(stdout, usage)
		return 0
	case "version", "--version":
		fmt.Fprintf(stdout, "schedguard %s\n", Version)
		return 0
	case "scan":
		opts, err := parseScanArgs(args[1:])
		if err != nil {
			fmt.Fprintf(stderr, "schedguard: %v\n\n%s", err, usage)
			return 2
		}
		return runScan(opts, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "schedguard: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}

func parseScanArgs(args []string) (*options, error) {
	opts := &options{
		path: ".", tz: "UTC", years: 2, from: time.Now(),
		format: "text",
		failOn: map[string]bool{audit.TypeDSTSkip: true, audit.TypeDSTRepeat: true},
	}
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "--") {
			positional = append(positional, arg)
			continue
		}
		name, value, hasValue := strings.Cut(arg[2:], "=")
		if !hasValue {
			if i+1 >= len(args) {
				return nil, fmt.Errorf("flag --%s needs a value", name)
			}
			i++
			value = args[i]
		}
		switch name {
		case "tz":
			opts.tz = value
		case "years":
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 || n > 10 {
				return nil, fmt.Errorf("--years must be an integer between 1 and 10, got %q", value)
			}
			opts.years = n
		case "from":
			t, err := parseFrom(value)
			if err != nil {
				return nil, err
			}
			opts.from = t
		case "duration":
			d, err := parseDuration(value)
			if err != nil {
				return nil, err
			}
			opts.duration = d
		case "format":
			if value != "text" && value != "json" {
				return nil, fmt.Errorf("--format must be text or json, got %q", value)
			}
			opts.format = value
		case "fail-on":
			set, err := parseFailOn(value)
			if err != nil {
				return nil, err
			}
			opts.failOn = set
			opts.failOnExplicit = true
		default:
			return nil, fmt.Errorf("unknown flag --%s", name)
		}
	}
	if len(positional) > 1 {
		return nil, fmt.Errorf("expected at most one path, got %v", positional)
	}
	if len(positional) == 1 {
		opts.path = positional[0]
	}
	if _, err := time.LoadLocation(opts.tz); err != nil {
		return nil, fmt.Errorf("unknown timezone %q", opts.tz)
	}
	return opts, nil
}

func parseFrom(value string) (time.Time, error) {
	if t, err := time.Parse("2006-01-02", value); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, value); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("--from must be YYYY-MM-DD or RFC3339, got %q", value)
}

func parseDuration(value string) (time.Duration, error) {
	if n, err := strconv.Atoi(value); err == nil {
		if n < 0 {
			return 0, fmt.Errorf("--duration must not be negative")
		}
		return time.Duration(n) * time.Minute, nil
	}
	d, err := time.ParseDuration(value)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("--duration must look like 90m, 2h, or bare minutes, got %q", value)
	}
	return d, nil
}

func parseFailOn(value string) (map[string]bool, error) {
	valid := map[string]bool{}
	for _, t := range audit.AllTypes {
		valid[t] = true
	}
	set := map[string]bool{}
	if strings.TrimSpace(value) == "" {
		return set, nil // --fail-on "" means: never fail
	}
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if !valid[part] {
			return nil, fmt.Errorf("unknown finding type %q in --fail-on (valid: %s)",
				part, strings.Join(audit.AllTypes, ","))
		}
		set[part] = true
	}
	return set, nil
}

func runScan(opts *options, stdout, stderr io.Writer) int {
	schedules, err := scan.Scan(opts.path)
	if err != nil {
		fmt.Fprintf(stderr, "schedguard: scanning %s: %v\n", opts.path, err)
		return 2
	}
	report, err := audit.Audit(schedules, audit.Options{
		DefaultTZ: opts.tz,
		From:      opts.from,
		Years:     opts.years,
		Duration:  opts.duration,
	})
	if err != nil {
		fmt.Fprintf(stderr, "schedguard: %v\n", err)
		return 2
	}
	if opts.format == "json" {
		if err := writeJSON(stdout, opts, report); err != nil {
			fmt.Fprintf(stderr, "schedguard: %v\n", err)
			return 2
		}
	} else {
		writeText(stdout, opts, report)
	}
	for _, f := range report.Findings {
		if opts.failOn[f.Type] && (f.Severity != "info" || opts.failOnExplicit) {
			return 1
		}
	}
	return 0
}

type jsonReport struct {
	Root      string                 `json:"root"`
	Timezone  string                 `json:"timezone"`
	From      string                 `json:"from"`
	Years     int                    `json:"years"`
	Schedules []audit.ScheduleReport `json:"schedules"`
	Findings  []audit.Finding        `json:"findings"`
	Summary   map[string]int         `json:"summary"`
}

func summarise(report *audit.Report) map[string]int {
	summary := map[string]int{
		"schedules": len(report.Schedules),
		"findings":  len(report.Findings),
	}
	for _, f := range report.Findings {
		summary[f.Type]++
		summary["severity:"+f.Severity]++
	}
	return summary
}

func writeJSON(w io.Writer, opts *options, report *audit.Report) error {
	out := jsonReport{
		Root: opts.path, Timezone: opts.tz,
		From: opts.from.Format(time.RFC3339), Years: opts.years,
		Schedules: report.Schedules, Findings: report.Findings,
		Summary: summarise(report),
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

func writeText(w io.Writer, opts *options, report *audit.Report) {
	fmt.Fprintf(w, "schedguard scan of %s\n", opts.path)
	fmt.Fprintf(w, "simulating %d year(s) from %s, default timezone %s\n\n",
		opts.years, opts.from.Format("2006-01-02"), opts.tz)

	if len(report.Schedules) == 0 {
		fmt.Fprintln(w, "No schedules found.")
		return
	}
	fmt.Fprintf(w, "Schedules found: %d\n", len(report.Schedules))
	for _, s := range report.Schedules {
		fmt.Fprintf(w, "  %s:%d  [%s]  %q  tz=%s (%s), %d run(s) in window\n",
			s.File, s.Line, s.Scheduler, s.Expression,
			s.EffectiveTimezone, s.TimezoneSource, s.RunsInWindow)
		if s.Note != "" {
			fmt.Fprintf(w, "      note: %s\n", s.Note)
		}
	}
	fmt.Fprintln(w)

	if len(report.Findings) == 0 {
		fmt.Fprintln(w, "No findings. Nothing to fix.")
		return
	}
	// Group counts by type for the summary line.
	counts := map[string]int{}
	for _, f := range report.Findings {
		counts[f.Type]++
	}
	var types []string
	for t := range counts {
		types = append(types, t)
	}
	sort.Strings(types)
	var parts []string
	for _, t := range types {
		parts = append(parts, fmt.Sprintf("%s=%d", t, counts[t]))
	}
	fmt.Fprintf(w, "Findings: %d (%s)\n\n", len(report.Findings), strings.Join(parts, ", "))

	for _, f := range report.Findings {
		fmt.Fprintf(w, "[%s] %s  %s:%d  [%s] %q tz=%s\n",
			strings.ToUpper(f.Severity), f.Type, f.File, f.Line,
			f.Scheduler, f.Expression, f.Timezone)
		fmt.Fprintf(w, "  %s\n", f.Detail)
		for _, d := range f.Dates {
			fmt.Fprintf(w, "    - %s\n", d)
		}
		if f.Count > len(f.Dates) && len(f.Dates) > 0 {
			fmt.Fprintf(w, "    ... and %d more in the window\n", f.Count-len(f.Dates))
		}
		fmt.Fprintf(w, "  fix: %s\n\n", f.Suggestion)
	}
}
