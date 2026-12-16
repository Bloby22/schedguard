package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

var dstFixture = map[string]string{
	"crontab": "TZ=Europe/Prague\n30 2 * * * /usr/local/bin/invoice\n",
}

func TestScanExitCodeOneOnDSTFinding(t *testing.T) {
	root := writeFixture(t, dstFixture)
	var out, errOut bytes.Buffer
	code := Run([]string{"scan", root, "--tz", "Europe/Prague", "--from", "2026-01-01"}, &out, &errOut)
	if code != 1 {
		t.Fatalf("exit = %d, want 1; stdout=%s stderr=%s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "dst-skip") ||
		!strings.Contains(out.String(), "2026-03-29 02:30") {
		t.Fatalf("output missing DST finding:\n%s", out.String())
	}
}

func TestScanExitCodeZeroWhenClean(t *testing.T) {
	root := writeFixture(t, map[string]string{
		"crontab": "TZ=Europe/Prague\n30 4 * * * /usr/local/bin/report\n",
	})
	var out, errOut bytes.Buffer
	code := Run([]string{"scan", root, "--from", "2026-01-01"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit = %d, want 0; stdout=%s", code, out.String())
	}
}

func TestScanFailOnSelection(t *testing.T) {
	root := writeFixture(t, dstFixture)
	var out, errOut bytes.Buffer
	// DST findings exist but are not in the fail-on list.
	code := Run([]string{"scan", root, "--from", "2026-01-01", "--fail-on", "overlap"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit = %d, want 0 with --fail-on overlap", code)
	}
	out.Reset()
	code = Run([]string{"scan", root, "--from", "2026-01-01", "--fail-on", "dst-repeat"}, &out, &errOut)
	if code != 1 {
		t.Fatalf("exit = %d, want 1 with --fail-on dst-repeat", code)
	}
}

func TestScanJSONOutput(t *testing.T) {
	root := writeFixture(t, dstFixture)
	var out, errOut bytes.Buffer
	code := Run([]string{"scan", root, "--from", "2026-01-01", "--format", "json"}, &out, &errOut)
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	var decoded struct {
		Schedules []map[string]any `json:"schedules"`
		Findings  []struct {
			Type  string   `json:"type"`
			Dates []string `json:"dates"`
		} `json:"findings"`
		Summary map[string]int `json:"summary"`
	}
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out.String())
	}
	if len(decoded.Schedules) != 1 {
		t.Fatalf("schedules = %v", decoded.Schedules)
	}
	foundSkip := false
	for _, f := range decoded.Findings {
		if f.Type == "dst-skip" && len(f.Dates) > 0 &&
			strings.Contains(f.Dates[0], "2026-03-29") {
			foundSkip = true
		}
	}
	if !foundSkip {
		t.Fatalf("JSON findings missing dst-skip 2026-03-29: %+v", decoded.Findings)
	}
	if decoded.Summary["schedules"] != 1 {
		t.Fatalf("summary = %v", decoded.Summary)
	}
}

func TestUsageErrorsExitTwo(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"bogus"},
		{"scan", "--tz", "Mars/Olympus"},
		{"scan", "--years", "99"},
		{"scan", "--format", "yaml"},
		{"scan", "--fail-on", "nope"},
		{"scan", "/definitely/not/a/real/path"},
		{"scan", "a", "b"},
	} {
		var out, errOut bytes.Buffer
		if code := Run(args, &out, &errOut); code != 2 {
			t.Errorf("Run(%v) = %d, want 2", args, code)
		}
	}
}

func TestHelpAndVersion(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := Run([]string{"--help"}, &out, &errOut); code != 0 ||
		!strings.Contains(out.String(), "schedguard scan") {
		t.Fatalf("help: code=%d out=%s", code, out.String())
	}
	out.Reset()
	if code := Run([]string{"version"}, &out, &errOut); code != 0 ||
		!strings.Contains(out.String(), Version) {
		t.Fatalf("version: code=%d out=%s", code, out.String())
	}
}

func TestFlagsAfterPathAndEqualsForm(t *testing.T) {
	root := writeFixture(t, dstFixture)
	var out, errOut bytes.Buffer
	code := Run([]string{"scan", "--from=2026-01-01", root, "--years=1"}, &out, &errOut)
	if code != 1 {
		t.Fatalf("exit = %d, want 1; stderr=%s", code, errOut.String())
	}
}

func TestDenseScheduleInfoDoesNotFailByDefault(t *testing.T) {
	root := writeFixture(t, map[string]string{
		"crontab": "TZ=Europe/Prague\n*/5 * * * * /usr/local/bin/heartbeat\n",
	})
	var out, errOut bytes.Buffer
	if code := Run([]string{"scan", root, "--from", "2026-01-01"}, &out, &errOut); code != 0 {
		t.Fatalf("dense info findings must not fail by default, exit = %d\n%s", code, out.String())
	}
	out.Reset()
	if code := Run([]string{"scan", root, "--from", "2026-01-01", "--fail-on", "dst-skip"}, &out, &errOut); code != 1 {
		t.Fatalf("explicit --fail-on dst-skip must count info findings, exit = %d", code)
	}
}
