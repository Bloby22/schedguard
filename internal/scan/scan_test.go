package scan

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScanAllFileTypes(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, ".github/workflows/nightly.yml", `
name: nightly
on:
  schedule:
    - cron: '30 2 * * *'
    - cron: "0 12 * * 1"
`)
	writeFile(t, root, "k8s/job.yaml", `
apiVersion: batch/v1
kind: CronJob
metadata:
  name: report
spec:
  schedule: "30 2 * * *"
  timeZone: Europe/Prague
  concurrencyPolicy: Forbid
  startingDeadlineSeconds: 600
`)
	writeFile(t, root, "systemd/backup.timer", `
[Timer]
OnCalendar=*-*-* 02:30:00
Persistent=true
`)
	writeFile(t, root, "cron/crontab", `
# comment
TZ=Europe/Prague
30 2 * * * /usr/local/bin/invoice
@daily /usr/local/bin/cleanup
PATH=/usr/bin
`)
	writeFile(t, root, "src/Jobs.java", `
class Jobs {
  @Scheduled(cron = "0 30 2 * * ?")
  void run() {}
}
`)
	writeFile(t, root, "README.md", "30 2 * * * not a schedule file\n")
	writeFile(t, root, ".git/config", "30 2 * * * ignored\n")

	schedules, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	byScheduler := map[Scheduler][]Schedule{}
	for _, s := range schedules {
		byScheduler[s.Scheduler] = append(byScheduler[s.Scheduler], s)
	}
	if got := len(byScheduler[GitHubActions]); got != 2 {
		t.Errorf("github-actions: got %d, want 2 (%v)", got, schedules)
	}
	if got := len(byScheduler[Kubernetes]); got != 1 {
		t.Fatalf("kubernetes: got %d, want 1", got)
	}
	k8s := byScheduler[Kubernetes][0]
	if k8s.Timezone != "Europe/Prague" {
		t.Errorf("k8s timezone = %q", k8s.Timezone)
	}
	if k8s.Metadata["concurrencyPolicy"] != "Forbid" ||
		k8s.Metadata["startingDeadlineSeconds"] != "600" {
		t.Errorf("k8s metadata = %v", k8s.Metadata)
	}
	if got := len(byScheduler[Systemd]); got != 1 {
		t.Fatalf("systemd: got %d, want 1", got)
	}
	if byScheduler[Systemd][0].Metadata["Persistent"] != "true" {
		t.Errorf("systemd metadata = %v", byScheduler[Systemd][0].Metadata)
	}
	if got := len(byScheduler[Cron]); got != 2 {
		t.Fatalf("cron: got %d, want 2 (%v)", got, byScheduler[Cron])
	}
	if byScheduler[Cron][0].Timezone != "Europe/Prague" {
		t.Errorf("crontab TZ not picked up: %q", byScheduler[Cron][0].Timezone)
	}
	if got := len(byScheduler[Quartz]); got != 1 {
		t.Errorf("quartz: got %d, want 1", got)
	}
	for _, s := range schedules {
		if s.Line <= 0 || s.File == "" || s.Expression == "" {
			t.Errorf("incomplete schedule: %+v", s)
		}
	}
}

func TestScanYAMLWithoutCronJobKindIsIgnored(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "values.yaml", "schedule: \"30 2 * * *\"\n")
	schedules, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(schedules) != 0 {
		t.Fatalf("bare schedule: outside CronJob must be ignored, got %v", schedules)
	}
}

func TestScanMultiDocumentYAMLMetadataIsolation(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "jobs.yaml", `
apiVersion: batch/v1
kind: CronJob
spec:
  schedule: "30 2 * * *"
  timeZone: Europe/Prague
---
apiVersion: batch/v1
kind: CronJob
spec:
  schedule: "0 4 * * *"
`)
	schedules, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(schedules) != 2 {
		t.Fatalf("got %d schedules: %v", len(schedules), schedules)
	}
	if schedules[0].Timezone != "Europe/Prague" {
		t.Errorf("first doc timezone = %q", schedules[0].Timezone)
	}
	if schedules[1].Timezone != "" {
		t.Errorf("second doc must not inherit timezone, got %q", schedules[1].Timezone)
	}
}

func TestScanMissingPath(t *testing.T) {
	if _, err := Scan(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("scanning a missing path must error")
	}
}
