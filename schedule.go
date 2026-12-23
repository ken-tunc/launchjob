package main

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// maxCalendarEntries bounds how many StartCalendarInterval entries one job may
// expand to. launchd has no ranges or steps, so each combination is an entry.
const maxCalendarEntries = 2000

// atTolerance absorbs launchd firing a one-shot job slightly early.
const atTolerance = 5 * time.Second

// Schedule holds exactly one of Cron, EverySeconds and At.
type Schedule struct {
	Cron         string     `json:"cron,omitempty"`
	EverySeconds int        `json:"every_seconds,omitempty"`
	At           *time.Time `json:"at,omitempty"`
}

// atLocal reads At as a wall clock time in the current time zone, which is how
// launchd reads the calendar entry. This keeps the two in step when the Mac
// moves to another time zone.
func (s Schedule) atLocal() time.Time {
	const wallClock = "2006-01-02 15:04:05"
	// When clocks go back, an hour repeats and time.Date would pick the first
	// one, so keep the exact time while the time zone has not changed.
	if t := s.At.Local(); t.Format(wallClock) == s.At.Format(wallClock) {
		return t
	}
	y, m, d := s.At.Date()
	return time.Date(y, m, d, s.At.Hour(), s.At.Minute(), s.At.Second(), 0, time.Local)
}

func (s Schedule) String() string {
	switch {
	case s.Cron != "":
		return "cron " + s.Cron
	case s.At != nil:
		return "at " + s.atLocal().Format("2006-01-02 15:04")
	default:
		return "every " + (time.Duration(s.EverySeconds) * time.Second).String()
	}
}

// Next returns the next scheduled time after now, or nil when it is unknown.
// launchd counts StartInterval from when it loaded the job and does not expose
// that, so interval schedules have no reliable answer.
func (s Schedule) Next(now time.Time) *time.Time {
	switch {
	case s.Cron != "":
		c, err := parseCron(s.Cron)
		if err != nil {
			return nil
		}
		if t, ok := c.next(now); ok {
			return &t
		}
	case s.At != nil:
		if t := s.atLocal(); t.After(now) {
			return &t
		}
	}
	return nil
}

func (s Schedule) due(now time.Time) bool {
	return s.At != nil && !now.Before(s.atLocal().Add(-atTolerance))
}

type cronField struct {
	name     string
	min, max int
	names    []string // names[i] stands for min+i
}

var cronFields = [5]cronField{
	{name: "minute", min: 0, max: 59},
	{name: "hour", min: 0, max: 23},
	{name: "day of month", min: 1, max: 31},
	{name: "month", min: 1, max: 12, names: strings.Fields("jan feb mar apr may jun jul aug sep oct nov dec")},
	{name: "day of week", min: 0, max: 7, names: strings.Fields("sun mon tue wed thu fri sat")},
}

var cronMacros = map[string]string{
	"@hourly":   "0 * * * *",
	"@daily":    "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@weekly":   "0 0 * * 0",
	"@monthly":  "0 0 1 * *",
	"@yearly":   "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
}

// cronSpec stores the sorted values of each field. A nil field matches anything.
type cronSpec struct {
	minute, hour, dom, month, dow []int
}

func parseCron(expr string) (*cronSpec, error) {
	expr = strings.ToLower(strings.TrimSpace(expr))
	if m, ok := cronMacros[expr]; ok {
		expr = m
	}
	parts := strings.Fields(expr)
	if len(parts) != 5 {
		return nil, fmt.Errorf("cron expression %q must have 5 fields: minute hour day-of-month month day-of-week", expr)
	}
	var values [5][]int
	for i, p := range parts {
		v, err := cronFields[i].parse(p)
		if err != nil {
			return nil, err
		}
		values[i] = v
	}
	c := &cronSpec{values[0], values[1], values[2], values[3], values[4]}
	// cron ORs the two day fields, except that a field starting with "*" (such
	// as "*/2") is ANDed. launchd can only express OR, so reject the AND form.
	either := parts[2][0] != '*' && parts[4][0] != '*'
	if either && (c.dom == nil || c.dow == nil) {
		c.dom, c.dow = nil, nil // a full range such as "1-31" already matches every day
	}
	if !either && c.dom != nil && c.dow != nil {
		return nil, errors.New("launchd cannot combine a stepped day field (*/n) with the other day field; list the days instead")
	}
	if _, ok := c.next(time.Now()); !ok {
		return nil, fmt.Errorf("cron expression %q never matches a real date", expr)
	}
	if n := len(c.calendarEntries()); n > maxCalendarEntries {
		return nil, fmt.Errorf("cron expression %q expands to %d launchd entries (limit %d); use --every or a simpler expression", expr, n, maxCalendarEntries)
	}
	return c, nil
}

func (f cronField) parse(s string) ([]int, error) {
	bad := func() error { return fmt.Errorf("invalid %s field %q in cron expression", f.name, s) }
	seen := map[int]bool{}
	for _, item := range strings.Split(s, ",") {
		rng, stepText, hasStep := strings.Cut(item, "/")
		step := 1
		if hasStep {
			n, err := strconv.ParseUint(stepText, 10, 16) // no sign
			if err != nil || n < 1 {
				return nil, bad()
			}
			step = int(n)
		}
		lo, hi := f.min, f.max
		if f.max == 7 {
			hi = 6 // "*" must not count Sunday twice
		}
		if rng != "*" {
			from, to, isRange := strings.Cut(rng, "-")
			var ok bool
			if lo, ok = f.value(from); !ok {
				return nil, bad()
			}
			switch {
			case isRange:
				if hi, ok = f.value(to); !ok || hi < lo {
					return nil, bad()
				}
			case !hasStep:
				hi = lo
			case f.max == 7:
				// Crons disagree on whether "5/2" reaches Sunday as day 7.
				return nil, fmt.Errorf("ambiguous day of week %q in cron expression: give a range such as 5-7/2, or list the days", item)
			}
		}
		for v := lo; v <= hi; v += step {
			if f.max == 7 && v == 7 {
				seen[0] = true
			} else {
				seen[v] = true
			}
		}
	}
	size := f.max - f.min + 1
	if f.max == 7 {
		size = 7
	}
	if len(seen) == size {
		return nil, nil
	}
	out := make([]int, 0, len(seen))
	for v := range seen {
		out = append(out, v)
	}
	slices.Sort(out)
	return out, nil
}

func (f cronField) value(s string) (int, bool) {
	if i := slices.Index(f.names, s); i >= 0 {
		return f.min + i, true
	}
	u, err := strconv.ParseUint(s, 10, 16) // no sign
	n := int(u)
	return n, err == nil && n >= f.min && n <= f.max
}

func matches(set []int, v int) bool { return set == nil || slices.Contains(set, v) }

func (c *cronSpec) matchesDay(t time.Time) bool {
	if !matches(c.month, int(t.Month())) {
		return false
	}
	dom, dow := matches(c.dom, t.Day()), matches(c.dow, int(t.Weekday()))
	if c.dom != nil && c.dow != nil {
		return dom || dow
	}
	return dom && dow
}

// next walks real time rather than building wall-clock times, which are missing
// or ambiguous when clocks change.
func (c *cronSpec) next(now time.Time) (time.Time, bool) {
	t := now.Truncate(time.Minute).Add(time.Minute)
	// Eight years covers February 29 across a skipped leap year.
	for end := now.AddDate(8, 0, 1); t.Before(end); {
		if !c.matchesDay(t) {
			y, m, d := t.Date()
			// Where clocks skip midnight, this can come out as earlier today.
			if midnight := time.Date(y, m, d+1, 0, 0, 0, 0, t.Location()); midnight.After(t) {
				t = midnight
				continue
			}
		} else if matches(c.hour, t.Hour()) && matches(c.minute, t.Minute()) {
			return t, true
		}
		t = t.Add(time.Minute)
	}
	return time.Time{}, false
}

type calendarKey struct {
	name  string
	value int
}

// calendarEntries expands the expression to StartCalendarInterval entries.
func (c *cronSpec) calendarEntries() [][]calendarKey {
	minute := c.minute
	if minute == nil && c.hour == nil && c.dom == nil && c.month == nil && c.dow == nil {
		// Avoid relying on how launchd treats an entry with no keys.
		for m := range 60 {
			minute = append(minute, m)
		}
	}
	expand := func(dom, dow []int) [][]calendarKey {
		entries := [][]calendarKey{nil}
		for _, f := range []struct {
			name   string
			values []int
		}{{"Month", c.month}, {"Day", dom}, {"Weekday", dow}, {"Hour", c.hour}, {"Minute", minute}} {
			if f.values == nil {
				continue
			}
			var out [][]calendarKey
			for _, e := range entries {
				for _, v := range f.values {
					out = append(out, append(slices.Clone(e), calendarKey{f.name, v}))
				}
			}
			entries = out
		}
		return entries
	}
	if c.dom != nil && c.dow != nil {
		return append(expand(c.dom, nil), expand(nil, c.dow)...)
	}
	return expand(c.dom, c.dow)
}

func parseEvery(s string) (int, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid --every %q: use a duration such as 30m or 6h", s)
	}
	if d < time.Minute || d%time.Second != 0 {
		return 0, fmt.Errorf("invalid --every %q: must be at least 1m, in whole seconds", s)
	}
	return int(d / time.Second), nil
}

// parseAt accepts "+30m", "15:04" (next occurrence), "2006-01-02 15:04" and
// RFC 3339. The result is a whole minute, the finest launchd can schedule.
func parseAt(s string, now time.Time) (time.Time, error) {
	t, err := parseAtTime(s, now)
	if err != nil {
		return time.Time{}, err
	}
	t = t.Local()
	if whole := t.Truncate(time.Minute); !whole.Equal(t) {
		t = whole.Add(time.Minute)
	}
	if !t.After(now) {
		return time.Time{}, fmt.Errorf("--at %q is in the past", s)
	}
	// launchd's calendar has no year, so a later date would fire a year early.
	if t.After(now.AddDate(1, 0, -1)) {
		return time.Time{}, fmt.Errorf("--at %q must be less than a year away", s)
	}
	return t, nil
}

func parseAtTime(s string, now time.Time) (time.Time, error) {
	if rest, ok := strings.CutPrefix(s, "+"); ok {
		if d, err := time.ParseDuration(rest); err == nil && d > 0 {
			return now.Add(d), nil
		}
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, now.Location()); err == nil {
			return t, nil
		}
	}
	if clock, err := time.Parse("15:04", s); err == nil {
		t := time.Date(now.Year(), now.Month(), now.Day(), clock.Hour(), clock.Minute(), 0, 0, now.Location())
		if !t.After(now) {
			t = time.Date(now.Year(), now.Month(), now.Day()+1, clock.Hour(), clock.Minute(), 0, 0, now.Location())
		}
		return t, nil
	}
	return time.Time{}, fmt.Errorf(`invalid --at %q: use "+30m", "15:04", "2006-01-02 15:04" or RFC 3339`, s)
}
