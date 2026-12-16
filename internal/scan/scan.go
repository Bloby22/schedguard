// Package scan walks a repository tree and extracts every schedule it
// can recognise: GitHub Actions cron, Kubernetes CronJob (and Argo
// CronWorkflow), systemd timers, crontab lines, and Quartz/Spring
// @Scheduled expressions. Parsing is deliberately line-based and
// dependency-free; it understands the small slice of YAML that carries
// schedules, not YAML in general.
package scan

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Scheduler identifies which system's semantics a schedule runs under.
type Scheduler string

const (
	GitHubActions Scheduler = "github-actions"
	Kubernetes    Scheduler = "kubernetes"
	ArgoWorkflows Scheduler = "argo-workflows"
	Systemd       Scheduler = "systemd"
	Cron          Scheduler = "cron"
	Quartz        Scheduler = "quartz"
)

// Schedule is one extracted schedule definition.
type Schedule struct {
	File       string            `json:"file"`
	Line       int               `json:"line"`
	Scheduler  Scheduler         `json:"scheduler"`
	Expression string            `json:"expression"`
	Timezone   string            `json:"timezone,omitempty"` // explicit hint from the file, "" if none
	Metadata   map[string]string `json:"metadata,omitempty"`
	Raw        string            `json:"-"`
}

var skipDirs = map[string]bool{
	".git": true, "vendor": true, "node_modules": true,
	".terraform": true, ".idea": true, ".vscode": true, "__pycache__": true,
}

const maxFileSize = 2 << 20 // 2 MiB

// Scan walks root (a directory, or a single file) and returns all
// schedules found, sorted by file and line.
func Scan(root string) ([]Schedule, error) {
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	var out []Schedule
	if !info.IsDir() {
		schedules, err := scanFile(root, filepath.Base(root))
		if err != nil {
			return nil, err
		}
		return schedules, nil
	}
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if fi, err := d.Info(); err == nil && fi.Size() > maxFileSize {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			rel = path
		}
		schedules, err := scanFile(path, filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		out = append(out, schedules...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		return out[i].Line < out[j].Line
	})
	return out, nil
}

func scanFile(path, rel string) ([]Schedule, error) {
	kind := classify(rel)
	if kind == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", rel, err)
	}
	switch kind {
	case "workflow":
		return scanWorkflow(rel, lines), nil
	case "yaml":
		return scanYAML(rel, lines), nil
	case "systemd":
		return scanSystemd(rel, lines), nil
	case "crontab":
		return scanCrontab(rel, lines), nil
	case "source":
		return scanSource(rel, lines), nil
	case "properties":
		return scanProperties(rel, lines), nil
	}
	return nil, nil
}

// classify decides how a file should be scanned, "" to ignore it.
func classify(rel string) string {
	lower := strings.ToLower(rel)
	base := filepath.Base(lower)
	ext := filepath.Ext(lower)
	switch {
	case strings.Contains(lower, ".github/workflows/") && (ext == ".yml" || ext == ".yaml"):
		return "workflow"
	case ext == ".timer":
		return "systemd"
	case ext == ".yml" || ext == ".yaml":
		return "yaml"
	case base == "crontab" || strings.HasSuffix(base, ".cron") ||
		strings.Contains(lower, "cron.d/") || strings.Contains(lower, "crontab"):
		return "crontab"
	case ext == ".java" || ext == ".kt" || ext == ".kts" || ext == ".scala":
		return "source"
	case ext == ".properties":
		return "properties"
	}
	return ""
}

var (
	// cron: '30 2 * * *'  /  - cron: "30 2 * * *"  /  cron: 30 2 * * *
	yamlCronRe     = regexp.MustCompile(`^\s*-?\s*cron\s*:\s*(.+?)\s*$`)
	yamlScheduleRe = regexp.MustCompile(`^\s*schedule\s*:\s*(.+?)\s*$`)
	yamlKindRe     = regexp.MustCompile(`^\s*kind\s*:\s*(\S+)\s*$`)
	yamlFieldRe    = regexp.MustCompile(`^\s*(timeZone|concurrencyPolicy|startingDeadlineSeconds|timezone)\s*:\s*(.+?)\s*$`)
	scheduledRe    = regexp.MustCompile(`@Scheduled\s*\([^)]*cron\s*=\s*"([^"]+)"`)
	propertiesRe   = regexp.MustCompile(`(?i)cron_?expression\s*[=:]\s*(.+?)\s*$`)
)

// unquote strips one layer of YAML quoting and trailing comments.
func unquote(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && (v[0] == '\'' || v[0] == '"') {
		if end := strings.IndexByte(v[1:], v[0]); end >= 0 {
			return v[1 : 1+end]
		}
		return strings.Trim(v, `'"`)
	}
	if i := strings.Index(v, " #"); i >= 0 {
		v = strings.TrimSpace(v[:i])
	}
	return v
}

func scanWorkflow(rel string, lines []string) []Schedule {
	var out []Schedule
	for i, line := range lines {
		if m := yamlCronRe.FindStringSubmatch(line); m != nil {
			out = append(out, Schedule{
				File: rel, Line: i + 1, Scheduler: GitHubActions,
				Expression: unquote(m[1]), Timezone: "UTC",
				Raw: strings.TrimSpace(line),
			})
		}
	}
	return out
}

// scanYAML handles Kubernetes CronJob / Argo CronWorkflow documents.
// Metadata (timeZone, concurrencyPolicy, startingDeadlineSeconds) is
// collected per YAML document (split on "---") and attached to the
// schedule(s) in that document.
func scanYAML(rel string, lines []string) []Schedule {
	type doc struct {
		kind     string
		meta     map[string]string
		schedule []Schedule
	}
	var docs []*doc
	cur := &doc{meta: map[string]string{}}
	docs = append(docs, cur)
	for i, line := range lines {
		if strings.TrimSpace(line) == "---" {
			cur = &doc{meta: map[string]string{}}
			docs = append(docs, cur)
			continue
		}
		if m := yamlKindRe.FindStringSubmatch(line); m != nil && cur.kind == "" {
			cur.kind = m[1]
		}
		if m := yamlFieldRe.FindStringSubmatch(line); m != nil {
			cur.meta[m[1]] = unquote(m[2])
		}
		if m := yamlScheduleRe.FindStringSubmatch(line); m != nil {
			cur.schedule = append(cur.schedule, Schedule{
				File: rel, Line: i + 1,
				Expression: unquote(m[1]),
				Raw:        strings.TrimSpace(line),
			})
		}
		// Quartz-style cronExpression inside YAML config.
		if strings.Contains(line, "cronExpression") {
			if idx := strings.Index(line, ":"); idx >= 0 {
				cur.schedule = append(cur.schedule, Schedule{
					File: rel, Line: i + 1, Scheduler: Quartz,
					Expression: unquote(line[idx+1:]),
					Raw:        strings.TrimSpace(line),
				})
			}
		}
	}
	var out []Schedule
	for _, d := range docs {
		var scheduler Scheduler
		switch d.kind {
		case "CronJob":
			scheduler = Kubernetes
		case "CronWorkflow":
			scheduler = ArgoWorkflows
		}
		for _, s := range d.schedule {
			if s.Scheduler == Quartz {
				out = append(out, s)
				continue
			}
			if scheduler == "" {
				// A bare "schedule:" outside a CronJob is not
				// something we can attribute semantics to.
				continue
			}
			s.Scheduler = scheduler
			if tz := d.meta["timeZone"]; tz != "" {
				s.Timezone = tz
			} else if tz := d.meta["timezone"]; tz != "" {
				s.Timezone = tz
			}
			meta := map[string]string{}
			for _, k := range []string{"concurrencyPolicy", "startingDeadlineSeconds"} {
				if v, ok := d.meta[k]; ok {
					meta[k] = v
				}
			}
			if len(meta) > 0 {
				s.Metadata = meta
			}
			out = append(out, s)
		}
	}
	return out
}

func scanSystemd(rel string, lines []string) []Schedule {
	meta := map[string]string{}
	var out []Schedule
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		for _, key := range []string{"Persistent", "RandomizedDelaySec", "AccuracySec"} {
			if strings.HasPrefix(trimmed, key+"=") {
				meta[key] = strings.TrimSpace(strings.TrimPrefix(trimmed, key+"="))
			}
		}
	}
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "OnCalendar=") {
			expr := strings.TrimSpace(strings.TrimPrefix(trimmed, "OnCalendar="))
			if expr == "" {
				continue // empty assignment resets the list in systemd
			}
			s := Schedule{
				File: rel, Line: i + 1, Scheduler: Systemd,
				Expression: expr, Raw: trimmed,
			}
			if len(meta) > 0 {
				s.Metadata = map[string]string{}
				for k, v := range meta {
					s.Metadata[k] = v
				}
			}
			out = append(out, s)
		}
	}
	return out
}

var envLineRe = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$`)

func scanCrontab(rel string, lines []string) []Schedule {
	var out []Schedule
	tz := ""
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if m := envLineRe.FindStringSubmatch(trimmed); m != nil &&
			!strings.Contains(m[1], " ") && len(strings.Fields(trimmed)) <= 2 &&
			(m[1] == "TZ" || m[1] == "CRON_TZ" || strings.ToUpper(m[1]) == m[1]) {
			if m[1] == "TZ" || m[1] == "CRON_TZ" {
				tz = strings.Trim(m[2], `"'`)
			}
			continue
		}
		fields := strings.Fields(trimmed)
		var expr string
		switch {
		case strings.HasPrefix(fields[0], "@") && len(fields) >= 2:
			expr = fields[0]
		case len(fields) >= 6:
			// 5 schedule fields; the rest is user (cron.d) and/or
			// command, which we do not need.
			expr = strings.Join(fields[:5], " ")
		default:
			continue
		}
		out = append(out, Schedule{
			File: rel, Line: i + 1, Scheduler: Cron,
			Expression: expr, Timezone: tz, Raw: trimmed,
		})
	}
	return out
}

func scanSource(rel string, lines []string) []Schedule {
	var out []Schedule
	for i, line := range lines {
		if m := scheduledRe.FindStringSubmatch(line); m != nil {
			out = append(out, Schedule{
				File: rel, Line: i + 1, Scheduler: Quartz,
				Expression: m[1], Raw: strings.TrimSpace(line),
			})
		}
	}
	return out
}

func scanProperties(rel string, lines []string) []Schedule {
	var out []Schedule
	for i, line := range lines {
		if m := propertiesRe.FindStringSubmatch(line); m != nil {
			out = append(out, Schedule{
				File: rel, Line: i + 1, Scheduler: Quartz,
				Expression: strings.TrimSpace(m[1]), Raw: strings.TrimSpace(line),
			})
		}
	}
	return out
}
