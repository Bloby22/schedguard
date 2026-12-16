package spec

import "testing"

func TestParseCronBasic(t *testing.T) {
	s, err := ParseCron("30 2 * * *")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Minutes) != 1 || s.Minutes[0] != 30 || len(s.Hours) != 1 || s.Hours[0] != 2 {
		t.Fatalf("unexpected spec: %+v", s)
	}
	if s.DomRestricted || s.DowRestricted {
		t.Fatalf("wildcards must be unrestricted: %+v", s)
	}
}

func TestParseCronStepsRangesNames(t *testing.T) {
	s, err := ParseCron("*/15 9-17 * JAN-MAR MON-FRI")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Minutes) != 4 || s.Minutes[3] != 45 {
		t.Fatalf("minutes: %v", s.Minutes)
	}
	if len(s.Hours) != 9 {
		t.Fatalf("hours: %v", s.Hours)
	}
	if !s.Months[2] || s.Months[5] {
		t.Fatalf("months: %v", s.Months)
	}
	if !s.Dow[1] || !s.Dow[5] || s.Dow[0] {
		t.Fatalf("dow: %v", s.Dow)
	}
}

func TestParseCronSundaySeven(t *testing.T) {
	s, err := ParseCron("0 0 * * 7")
	if err != nil {
		t.Fatal(err)
	}
	if !s.Dow[0] {
		t.Fatalf("7 must normalise to Sunday (0): %v", s.Dow)
	}
}

func TestParseCronShortcuts(t *testing.T) {
	for expr, wantHour := range map[string]int{"@daily": 0, "@hourly": 0, "@weekly": 0} {
		s, err := ParseCron(expr)
		if err != nil {
			t.Fatalf("%s: %v", expr, err)
		}
		if s.Hours[0] != wantHour {
			t.Fatalf("%s hours %v", expr, s.Hours)
		}
	}
	if _, err := ParseCron("@reboot"); err == nil {
		t.Fatal("@reboot must be an error")
	}
}

func TestParseCronQuartz(t *testing.T) {
	s, err := ParseCron("0 30 2 ? * MON-FRI")
	if err != nil {
		t.Fatal(err)
	}
	if s.Minutes[0] != 30 || s.Hours[0] != 2 || !s.Dow[3] {
		t.Fatalf("unexpected quartz spec: %+v", s)
	}
	if s.Note == "" {
		t.Fatal("dropping seconds must be noted")
	}
}

func TestParseCronErrors(t *testing.T) {
	for _, expr := range []string{
		"", "30 2 * *", "61 2 * * *", "30 24 * * *", "30 2 32 * *",
		"30 2 * 13 *", "30 2 * * 8", "*/0 * * * *", "x * * * *",
		"30 2 * * FOO", "@sometimes",
	} {
		if _, err := ParseCron(expr); err == nil {
			t.Errorf("ParseCron(%q) succeeded, want error", expr)
		}
	}
}

// The Vixie rule: both day fields restricted means OR.
func TestMatchDateDomDowOrRule(t *testing.T) {
	s, err := ParseCron("0 0 1 * 1") // 1st of month OR Monday
	if err != nil {
		t.Fatal(err)
	}
	// 2026-06-01 is a Monday and the 1st.
	if !s.MatchDate(2026, 6, 1, 1) {
		t.Fatal("1st and Monday must match")
	}
	// 2026-07-01 is a Wednesday but the 1st.
	if !s.MatchDate(2026, 7, 1, 3) {
		t.Fatal("1st alone must match (OR rule)")
	}
	// 2026-06-08 is a Monday but not the 1st.
	if !s.MatchDate(2026, 6, 8, 1) {
		t.Fatal("Monday alone must match (OR rule)")
	}
	// 2026-06-09 is a Tuesday, not the 1st.
	if s.MatchDate(2026, 6, 9, 2) {
		t.Fatal("neither must not match")
	}
}

func TestParseSystemd(t *testing.T) {
	cases := []struct {
		expr     string
		wantHour int
		wantMin  int
		wantTZ   string
	}{
		{"daily", 0, 0, ""},
		{"*-*-* 02:30:00", 2, 30, ""},
		{"Mon..Fri *-*-* 02:30", 2, 30, ""},
		{"Mon,Wed,Fri 04:15", 4, 15, ""},
		{"*-*-01 03:00", 3, 0, ""},
		{"*-*-* 02:30:00 Europe/Prague", 2, 30, "Europe/Prague"},
		{"*-*-* 02:30 UTC", 2, 30, "UTC"},
		{"02:30", 2, 30, ""},
		{"hourly", 0, 0, ""},
	}
	for _, c := range cases {
		s, tz, err := ParseSystemd(c.expr)
		if err != nil {
			t.Errorf("ParseSystemd(%q): %v", c.expr, err)
			continue
		}
		if tz != c.wantTZ {
			t.Errorf("ParseSystemd(%q) tz = %q, want %q", c.expr, tz, c.wantTZ)
		}
		found := false
		for _, h := range s.Hours {
			if h == c.wantHour {
				found = true
			}
		}
		if !found || s.Minutes[0] != c.wantMin {
			t.Errorf("ParseSystemd(%q) = hours %v minutes %v", c.expr, s.Hours, s.Minutes)
		}
	}
}

func TestParseSystemdWeekdayRange(t *testing.T) {
	s, _, err := ParseSystemd("Mon..Fri *-*-* 02:30")
	if err != nil {
		t.Fatal(err)
	}
	if !s.DowRestricted || !s.Dow[1] || !s.Dow[5] || s.Dow[6] || s.Dow[0] {
		t.Fatalf("dow: %v", s.Dow)
	}
}

func TestParseSystemdErrors(t *testing.T) {
	for _, expr := range []string{"", "fortnightly", "*-*-* 25:00", "Funday *-*-* 02:30", "2026-13-01 02:30"} {
		if _, _, err := ParseSystemd(expr); err == nil {
			t.Errorf("ParseSystemd(%q) succeeded, want error", expr)
		}
	}
}
