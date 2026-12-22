package main

import (
	"reflect"
	"testing"
	"time"
)

func TestCronNext(t *testing.T) {
	now := time.Date(2026, 12, 22, 9, 0, 30, 0, time.UTC) // Tuesday
	for expr, want := range map[string]string{
		"0 9 * * 1-5":    "2026-12-23 09:00",
		"*/15 * * * *":   "2026-12-22 09:15",
		"0 9 * * sun":    "2026-12-27 09:00",
		"0 9 * * 7":      "2026-12-27 09:00",
		"30 8 1 jan *":   "2027-01-01 08:30",
		"0 0 29 2 *":     "2028-02-29 00:00",
		"0 0 31 * 3":     "2026-12-23 00:00", // either day field may match
		"0 0 1-31 * 1":   "2026-12-23 00:00", // a full range is not "*": every day
		"0 0 1 * 0-6":    "2026-12-23 00:00",
		"0 0 */1 * 1":    "2026-12-28 00:00", // starts with "*": Mondays only
		"0 0 1-31 * */3": "2026-12-23 00:00",
		"0 0 * * 5-7/2":  "2026-12-25 00:00",
		"@daily":         "2026-12-23 00:00",
		"5,1 9-10 * * *": "2026-12-22 09:01",
	} {
		c, err := parseCron(expr)
		if err != nil {
			t.Errorf("%s: %v", expr, err)
			continue
		}
		got, _ := c.next(now)
		if got.Format("2006-01-02 15:04") != want {
			t.Errorf("%s: got %s, want %s", expr, got, want)
		}
	}
}

func TestCronNextSkipsDaylightSavingGap(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip(err)
	}
	c, err := parseCron("30 2 * * *")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := c.next(time.Date(2026, 3, 7, 12, 0, 0, 0, loc)) // 02:30 is missing on March 8
	if want := time.Date(2026, 3, 9, 2, 30, 0, 0, loc); !got.Equal(want) {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestCronRejects(t *testing.T) {
	for _, expr := range []string{
		"", "* * * *", "60 * * * *", "0 24 * * *", "0 0 0 * *", "0 0 * 13 *", "0 0 * * 8",
		"5-1 * * * *", "*/0 * * * *", "a * * * *", "+1 * * * *", "*/+2 * * * *", ", * * * *", "0 0 31 2 *", "0 0 */2 * 1",
		"*/2 */2 */2 */2 *", "0 0 * * 5/2",
	} {
		if _, err := parseCron(expr); err == nil {
			t.Errorf("%q was accepted", expr)
		}
	}
}

func TestCalendarEntries(t *testing.T) {
	for expr, want := range map[string][][]calendarKey{
		"0 9 * * 1,3": {
			{{"Weekday", 1}, {"Hour", 9}, {"Minute", 0}},
			{{"Weekday", 3}, {"Hour", 9}, {"Minute", 0}},
		},
		"0 9 1 * 1": {
			{{"Day", 1}, {"Hour", 9}, {"Minute", 0}},
			{{"Weekday", 1}, {"Hour", 9}, {"Minute", 0}},
		},
	} {
		c, err := parseCron(expr)
		if err != nil {
			t.Fatal(err)
		}
		if got := c.calendarEntries(); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, want %v", expr, got, want)
		}
	}
	for _, expr := range []string{"0 9 1-31 * 1", "0 9 1 * 0-6"} {
		c, err := parseCron(expr)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := c.calendarEntries(), [][]calendarKey{{{"Hour", 9}, {"Minute", 0}}}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, want %v", expr, got, want)
		}
	}
	c, err := parseCron("* * * * *")
	if err != nil {
		t.Fatal(err)
	}
	if n := len(c.calendarEntries()); n != 60 {
		t.Errorf("every minute: got %d entries, want 60", n)
	}
}

func TestAtFollowsTheTimeZone(t *testing.T) {
	old := time.Local
	defer func() { time.Local = old }()
	time.Local = time.FixedZone("Tokyo", 9*3600)
	at := time.Date(2027, 1, 10, 15, 0, 0, 0, time.FixedZone("New York", -5*3600))
	s := Schedule{At: &at}
	fires := time.Date(2027, 1, 10, 15, 0, 0, 0, time.Local) // when launchd starts it
	if !s.due(fires) || s.due(fires.Add(-time.Minute)) {
		t.Error("the job is not due at 15:00 local time")
	}
	if next := s.Next(fires.Add(-time.Hour)); next == nil || !next.Equal(fires) {
		t.Errorf("next: %v", next)
	}
}

func TestAtInTheRepeatedHour(t *testing.T) {
	old := time.Local
	defer func() { time.Local = old }()
	var err error
	if time.Local, err = time.LoadLocation("America/New_York"); err != nil {
		t.Skip(err)
	}
	now := time.Date(2026, 11, 1, 6, 10, 0, 0, time.UTC).Local() // the second 01:10 that night
	at, err := parseAt("+20m", now)
	if err != nil {
		t.Fatal(err)
	}
	s := Schedule{At: &at}
	if s.due(now) || !s.due(now.Add(20*time.Minute)) {
		t.Error("the job is not due 20 minutes later")
	}
	if next := s.Next(now); next == nil || !next.Equal(now.Add(20*time.Minute)) {
		t.Errorf("next: %v", next)
	}
}

func TestParseAt(t *testing.T) {
	now := time.Date(2026, 12, 22, 9, 0, 30, 0, time.Local)
	for in, want := range map[string]string{
		"+30m":             "2026-12-22 09:31", // rounded up to a whole minute
		"10:00":            "2026-12-22 10:00",
		"08:00":            "2026-12-23 08:00",
		"2026-12-24 07:05": "2026-12-24 07:05",
		"2026-12-24T07:05": "2026-12-24 07:05",
	} {
		got, err := parseAt(in, now)
		if err != nil || got.Format("2006-01-02 15:04") != want {
			t.Errorf("%s: got %s, %v; want %s", in, got, err, want)
		}
	}
	for _, in := range []string{"", "soon", "+0s", "-5m", "2026-12-21 10:00", "2028-01-01 10:00"} {
		if got, err := parseAt(in, now); err == nil {
			t.Errorf("%q was accepted as %s", in, got)
		}
	}
}
