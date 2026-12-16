// Package spec parses cron expressions and a subset of systemd
// OnCalendar expressions into a common calendar specification that the
// audit package can simulate across daylight-saving transitions.
package spec

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Spec is a calendar schedule: a set of minutes and hours on days
// selected by day-of-month, month, day-of-week (and optionally year).
type Spec struct {
	Minutes []int // sorted, 0-59
	Hours   []int // sorted, 0-23

	DomRestricted bool
	Dom           map[int]bool // 1-31, valid when DomRestricted
	Months        map[int]bool // 1-12, nil means every month
	DowRestricted bool
	Dow           map[int]bool // 0-6, 0 = Sunday, valid when DowRestricted
	Years         map[int]bool // nil means every year

	// Note records a modelling caveat from parsing, e.g. dropped
	// Quartz seconds.
	Note string
}

// MatchDate reports whether the calendar date matches the day fields.
// It implements the classic Vixie cron rule: when both day-of-month and
// day-of-week are restricted, a date matches if either field matches;
// when only one is restricted, that field governs.
func (s *Spec) MatchDate(year int, month int, day int, weekday int) bool {
	if s.Years != nil && !s.Years[year] {
		return false
	}
	if s.Months != nil && !s.Months[month] {
		return false
	}
	domOK := !s.DomRestricted || s.Dom[day]
	dowOK := !s.DowRestricted || s.Dow[weekday]
	if s.DomRestricted && s.DowRestricted {
		return domOK || dowOK
	}
	return domOK && dowOK
}

var monthNames = map[string]int{
	"JAN": 1, "FEB": 2, "MAR": 3, "APR": 4, "MAY": 5, "JUN": 6,
	"JUL": 7, "AUG": 8, "SEP": 9, "OCT": 10, "NOV": 11, "DEC": 12,
}

var dowNames = map[string]int{
	"SUN": 0, "MON": 1, "TUE": 2, "WED": 3, "THU": 4, "FRI": 5, "SAT": 6,
}

// ParseCron parses a 5-field cron expression, an @-shortcut, or a
// Quartz/Spring style 6/7-field expression (seconds first, "?" allowed;
// seconds and year are modelled as described in Spec.Note / Years).
func ParseCron(expr string) (*Spec, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, fmt.Errorf("empty cron expression")
	}
	if strings.HasPrefix(expr, "@") {
		return parseShortcut(expr)
	}
	fields := strings.Fields(expr)
	note := ""
	var years map[int]bool
	if len(fields) == 6 || len(fields) == 7 {
		// Quartz / Spring: sec min hour dom month dow [year].
		// Only treat as Quartz when it looks like one, otherwise a
		// 6-field line is more likely a crontab line with a command
		// that the scanner failed to strip.
		if !strings.Contains(expr, "?") && len(fields) == 6 {
			// Still accept: Spring @Scheduled is commonly written
			// without "?". Seconds are dropped for simulation.
		}
		if _, err := parseField(fields[0], 0, 59, nil); err != nil {
			return nil, fmt.Errorf("seconds field: %w", err)
		}
		note = "seconds field ignored for DST simulation (minute granularity)"
		if len(fields) == 7 {
			y, err := parseField(fields[6], 1970, 2199, nil)
			if err != nil {
				return nil, fmt.Errorf("year field: %w", err)
			}
			years = y
		}
		fields = fields[1:6]
	}
	if len(fields) != 5 {
		return nil, fmt.Errorf("expected 5 cron fields (minute hour day-of-month month day-of-week), got %d in %q", len(fields), expr)
	}
	// Quartz "?" means "no specific value".
	for i := range fields {
		if fields[i] == "?" {
			fields[i] = "*"
		}
	}
	minutes, err := parseField(fields[0], 0, 59, nil)
	if err != nil {
		return nil, fmt.Errorf("minute field %q: %w", fields[0], err)
	}
	hours, err := parseField(fields[1], 0, 23, nil)
	if err != nil {
		return nil, fmt.Errorf("hour field %q: %w", fields[1], err)
	}
	dom, err := parseField(fields[2], 1, 31, nil)
	if err != nil {
		return nil, fmt.Errorf("day-of-month field %q: %w", fields[2], err)
	}
	months, err := parseField(fields[3], 1, 12, monthNames)
	if err != nil {
		return nil, fmt.Errorf("month field %q: %w", fields[3], err)
	}
	dow, err := parseField(fields[4], 0, 7, dowNames)
	if err != nil {
		return nil, fmt.Errorf("day-of-week field %q: %w", fields[4], err)
	}
	// Normalise Sunday: both 0 and 7 mean Sunday.
	if dow[7] {
		dow[0] = true
		delete(dow, 7)
	}
	// A field is "restricted" unless it is exactly "*"; "*/2" counts
	// as restricted here, which keeps its values effective (some
	// cron dialects treat it as a star for the OR rule instead).
	s := &Spec{
		Minutes:       sortedKeys(minutes),
		Hours:         sortedKeys(hours),
		DomRestricted: fields[2] != "*",
		Dom:           dom,
		DowRestricted: fields[4] != "*",
		Dow:           dow,
		Years:         years,
		Note:          note,
	}
	if fields[3] != "*" {
		s.Months = months
	}
	return s, nil
}

func parseShortcut(expr string) (*Spec, error) {
	switch strings.ToLower(expr) {
	case "@hourly":
		return ParseCron("0 * * * *")
	case "@daily", "@midnight":
		return ParseCron("0 0 * * *")
	case "@weekly":
		return ParseCron("0 0 * * 0")
	case "@monthly":
		return ParseCron("0 0 1 * *")
	case "@yearly", "@annually":
		return ParseCron("0 0 1 1 *")
	case "@reboot":
		return nil, fmt.Errorf("@reboot has no calendar schedule to simulate")
	default:
		return nil, fmt.Errorf("unsupported cron shortcut %q", expr)
	}
}

// parseField parses one cron field: "*", "*/n", "a", "a-b", "a-b/n",
// "a/n" (treated as a-max/n, as in some cron dialects) and comma lists
// of those. Names are resolved through the names map when given.
func parseField(field string, min, max int, names map[string]int) (map[int]bool, error) {
	out := map[int]bool{}
	for _, part := range strings.Split(field, ",") {
		if part == "" {
			return nil, fmt.Errorf("empty list element")
		}
		base := part
		step := 1
		if i := strings.Index(part, "/"); i >= 0 {
			base = part[:i]
			n, err := strconv.Atoi(part[i+1:])
			if err != nil || n <= 0 {
				return nil, fmt.Errorf("invalid step in %q", part)
			}
			step = n
		}
		var lo, hi int
		switch {
		case base == "*":
			lo, hi = min, max
		case strings.Contains(base, "-"):
			bits := strings.SplitN(base, "-", 2)
			var err error
			if lo, err = parseValue(bits[0], names); err != nil {
				return nil, err
			}
			if hi, err = parseValue(bits[1], names); err != nil {
				return nil, err
			}
		default:
			v, err := parseValue(base, names)
			if err != nil {
				return nil, err
			}
			lo = v
			if strings.Contains(part, "/") {
				hi = max
			} else {
				hi = v
			}
		}
		if lo < min || hi > max || lo > hi {
			return nil, fmt.Errorf("range %d-%d outside allowed %d-%d", lo, hi, min, max)
		}
		for v := lo; v <= hi; v += step {
			out[v] = true
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("field %q selects nothing", field)
	}
	return out, nil
}

func parseValue(s string, names map[string]int) (int, error) {
	if names != nil {
		if v, ok := names[strings.ToUpper(s)]; ok {
			return v, nil
		}
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid value %q", s)
	}
	return v, nil
}

func sortedKeys(m map[int]bool) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	return keys
}

// --- systemd OnCalendar subset -------------------------------------------

var systemdWeekdays = map[string]int{
	"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
}

// ParseSystemd parses a reasonable subset of systemd.time calendar
// syntax and returns the spec plus an explicit timezone suffix if one
// was present (e.g. "*-*-* 02:30:00 Europe/Prague" or "... UTC").
//
// Supported: daily, weekly, monthly, yearly, annually, hourly,
// minutely; optional weekday list/range (Mon, Mon..Fri, Mon,Wed,Fri);
// optional date (*-*-*, *-MM-DD, *-*-DD, YYYY-MM-DD, with */n and
// comma lists in components); optional time HH:MM[:SS] (also *:MM and
// HH:*); a bare HH:MM means daily. Anything else is a clear error.
func ParseSystemd(expr string) (*Spec, string, error) {
	orig := strings.TrimSpace(expr)
	if orig == "" {
		return nil, "", fmt.Errorf("empty OnCalendar expression")
	}
	switch strings.ToLower(orig) {
	case "daily":
		s, err := ParseCron("0 0 * * *")
		return s, "", err
	case "weekly":
		s, err := ParseCron("0 0 * * 1")
		return s, "", err
	case "monthly":
		s, err := ParseCron("0 0 1 * *")
		return s, "", err
	case "yearly", "annually":
		s, err := ParseCron("0 0 1 1 *")
		return s, "", err
	case "hourly":
		s, err := ParseCron("0 * * * *")
		return s, "", err
	case "minutely":
		s, err := ParseCron("* * * * *")
		return s, "", err
	}

	tokens := strings.Fields(orig)
	tz := ""
	// Trailing timezone token: contains "/" (Area/City) or is UTC.
	if n := len(tokens); n > 1 {
		last := tokens[n-1]
		if strings.Contains(last, "/") || strings.EqualFold(last, "UTC") {
			tz = last
			tokens = tokens[:n-1]
		}
	}

	s := &Spec{Minutes: []int{0}, Hours: []int{0}}
	seenTime := false
	for _, tok := range tokens {
		switch {
		case isWeekdayToken(tok):
			dow, err := parseSystemdWeekdays(tok)
			if err != nil {
				return nil, "", err
			}
			s.DowRestricted = true
			s.Dow = dow
		case strings.Contains(tok, "-") && !strings.Contains(tok, ":"):
			if err := parseSystemdDate(tok, s); err != nil {
				return nil, "", err
			}
		case strings.Contains(tok, ":"):
			hours, minutes, err := parseSystemdTime(tok)
			if err != nil {
				return nil, "", err
			}
			s.Hours, s.Minutes = hours, minutes
			seenTime = true
		default:
			return nil, "", fmt.Errorf("unsupported OnCalendar token %q in %q", tok, orig)
		}
	}
	_ = seenTime
	if s.Dow == nil {
		s.Dow = map[int]bool{}
	}
	if s.Dom == nil {
		s.Dom = map[int]bool{}
	}
	return s, tz, nil
}

func isWeekdayToken(tok string) bool {
	first := strings.ToLower(tok)
	if i := strings.IndexAny(first, ",."); i >= 0 {
		first = first[:i]
	}
	_, ok := systemdWeekdays[first]
	return ok
}

func parseSystemdWeekdays(tok string) (map[int]bool, error) {
	out := map[int]bool{}
	for _, part := range strings.Split(tok, ",") {
		if i := strings.Index(part, ".."); i >= 0 {
			lo, ok1 := systemdWeekdays[strings.ToLower(part[:i])]
			hi, ok2 := systemdWeekdays[strings.ToLower(part[i+2:])]
			if !ok1 || !ok2 {
				return nil, fmt.Errorf("invalid weekday range %q", part)
			}
			// systemd ranges may wrap (Fri..Mon); walk forward.
			for d := lo; ; d = (d + 1) % 7 {
				out[d] = true
				if d == hi {
					break
				}
			}
			continue
		}
		d, ok := systemdWeekdays[strings.ToLower(part)]
		if !ok {
			return nil, fmt.Errorf("invalid weekday %q", part)
		}
		out[d] = true
	}
	return out, nil
}

func parseSystemdDate(tok string, s *Spec) error {
	parts := strings.Split(tok, "-")
	if len(parts) != 3 {
		return fmt.Errorf("unsupported OnCalendar date %q (want YYYY-MM-DD form)", tok)
	}
	year, err := parseSystemdComponent(parts[0], 1970, 2199)
	if err != nil {
		return fmt.Errorf("year in %q: %w", tok, err)
	}
	month, err := parseSystemdComponent(parts[1], 1, 12)
	if err != nil {
		return fmt.Errorf("month in %q: %w", tok, err)
	}
	day, err := parseSystemdComponent(parts[2], 1, 31)
	if err != nil {
		return fmt.Errorf("day in %q: %w", tok, err)
	}
	if parts[0] != "*" {
		s.Years = year
	}
	if parts[1] != "*" {
		s.Months = month
	}
	if parts[2] != "*" {
		s.DomRestricted = true
		s.Dom = day
	}
	return nil
}

// parseSystemdComponent handles "*", "n", "n,m" and "*/n" / "n..m".
func parseSystemdComponent(c string, min, max int) (map[int]bool, error) {
	c = strings.ReplaceAll(c, "..", "-")
	return parseField(c, min, max, nil)
}

func parseSystemdTime(tok string) (hours, minutes []int, err error) {
	parts := strings.Split(tok, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return nil, nil, fmt.Errorf("unsupported OnCalendar time %q", tok)
	}
	h, err := parseSystemdComponent(parts[0], 0, 23)
	if err != nil {
		return nil, nil, fmt.Errorf("hour in %q: %w", tok, err)
	}
	m, err := parseSystemdComponent(parts[1], 0, 59)
	if err != nil {
		return nil, nil, fmt.Errorf("minute in %q: %w", tok, err)
	}
	if len(parts) == 3 {
		if _, err := parseSystemdComponent(parts[2], 0, 59); err != nil {
			return nil, nil, fmt.Errorf("second in %q: %w", tok, err)
		}
	}
	return sortedKeys(h), sortedKeys(m), nil
}
