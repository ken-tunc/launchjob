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
		"0 0 1 mar *":    "2027-03-01 00:00",
		"0 0 29 2 *":     "2028-02-29 00:00",
		"0 0 31 * 3":     "2026-12-23 00:00", // either day field may match
		"0 0 1-31 * 1":   "2026-12-23 00:00", // a full range is not "*": every day
		"0 0 1 * 0-6":    "2026-12-23 00:00",
		"0 0 */1 * 1":    "2026-12-28 00:00", // starts with "*": Mondays only
		"0 0 1-31 * */3": "2026-12-23 00:00",
		"0 0 * * 5-7/2":  "2026-12-25 00:00",
		"@daily":         "2026-12-23 00:00",
		"5,1 9-10 * * *": "2026-12-22 09:01",
		"5-5 * * * *":    "2026-12-22 09:05",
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

func TestCronNextWhenClocksChange(t *testing.T) {
	for _, c := range []struct{ zone, expr, now, want string }{
		{"America/New_York", "30 2 * * *", "2026-03-07T12:00:00-05:00", "2026-03-09T02:30:00-04:00"},   // 02:30 is missing on March 8
		{"Australia/Lord_Howe", "* * * * *", "2026-04-05T01:58:59+11:00", "2026-04-05T01:59:00+11:00"}, // 01:59 comes twice
		{"Europe/Berlin", "*/30 * * * *", "2026-10-25T02:15:00+02:00", "2026-10-25T02:30:00+02:00"},    // so does 02:00
		{"America/Havana", "30 0 1 * *", "2026-10-31T12:00:00-04:00", "2026-11-01T00:30:00-04:00"},     // and 00:30
	} {
		loc, err := time.LoadLocation(c.zone)
		if err != nil {
			t.Fatal(err)
		}
		now, err := time.Parse(time.RFC3339, c.now)
		if err != nil {
			t.Fatal(err)
		}
		if got := (Schedule{Cron: c.expr}).Next(now.In(loc)); got == nil || got.Format(time.RFC3339) != c.want {
			t.Errorf("%s in %s: got %s, want %s", c.expr, c.zone, got, c.want)
		}
	}
}

func TestScheduleNextAndString(t *testing.T) {
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.Local)
	at := now.Add(time.Hour)
	for _, c := range []struct {
		s    Schedule
		text string
		next *time.Time
	}{
		{Schedule{Cron: "0 10 * * *"}, "cron 0 10 * * *", &at},
		{Schedule{Cron: "broken"}, "cron broken", nil},
		{Schedule{At: &at}, "at 2026-12-22 10:00", &at},
		{Schedule{At: &now}, "at 2026-12-22 09:00", nil},
		{Schedule{EverySeconds: 90}, "every 1m30s", nil},
	} {
		if got := c.s.String(); got != c.text {
			t.Errorf("got %q, want %q", got, c.text)
		}
		if got := c.s.Next(now); (got == nil) != (c.next == nil) || got != nil && !got.Equal(*c.next) {
			t.Errorf("%s: next is %v, want %v", c.text, got, c.next)
		}
	}
}

func TestDueToleratesAnEarlyStart(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.Local)
	for offset, want := range map[time.Duration]bool{-time.Minute: false, -atTolerance - 1: false, -atTolerance: true, -time.Second: true, time.Hour: true} {
		if got := (Schedule{At: &at}).due(at.Add(offset)); got != want {
			t.Errorf("%s after the scheduled time: due is %v", offset, got)
		}
	}
	if (Schedule{EverySeconds: 60}).due(at) {
		t.Error("an interval is due")
	}
}

func TestCronRejects(t *testing.T) {
	for _, expr := range []string{
		"", "* * * *", "60 * * * *", "0 24 * * *", "0 0 0 * *", "0 0 * 13 *", "0 0 * * 8",
		"5-1 * * * *", "*/0 * * * *", "a * * * *", "+1 * * * *", "*/+2 * * * *", ", * * * *", "0 0 31 2 *", "0 0 */2 * 1",
		"*/2 */2 */2 */2 *", "0 0 * * 5/2", "1-x * * * *", "1-60 * * * *", "0-40 0-9 * * 1-5",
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
	for expr, want := range map[string]int{
		"* * * * *":        60, // an entry without keys is avoided
		"* 9 * * *":        1,
		"* * 1 * *":        1,
		"* * * 1 *":        1,
		"* * * * 1":        1,
		"0-39 0-9 * * 1-5": maxCalendarEntries,
	} {
		c, err := parseCron(expr)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(c.calendarEntries()); n != want {
			t.Errorf("%s: got %d entries, want %d", expr, n, want)
		}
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
		"2027-12-21 09:00": "2027-12-21 09:00",
	} {
		got, err := parseAt(in, now)
		if err != nil || got.Format("2006-01-02 15:04") != want {
			t.Errorf("%s: got %s, %v; want %s", in, got, err, want)
		}
	}
	for _, in := range []string{"", "soon", "+0s", "-5m", "2026-12-21 10:00", "2027-12-22 09:00", "2028-01-01 10:00"} {
		if got, err := parseAt(in, now); err == nil {
			t.Errorf("%q was accepted as %s", in, got)
		}
	}
}
