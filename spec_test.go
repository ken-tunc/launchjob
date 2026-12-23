package main

import (
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// These tests compare the Go code with the Lean specification in lean/ on random
// inputs. The properties proved there hold for launchjob only as far as the two agree.

// askSpec sends lines to the specification and returns its answer to each.
func askSpec(t *testing.T, topic string, lines []string) []string {
	t.Helper()
	spec := os.Getenv("LAUNCHJOB_SPEC")
	if spec == "" {
		t.Skip("set LAUNCHJOB_SPEC to the binary built by `lake build` in lean/")
	}
	cmd := exec.Command(spec, topic)
	cmd.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	answers := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(answers) != len(lines) {
		t.Fatalf("got %d answers to %d lines", len(answers), len(lines))
	}
	return answers
}

func pick(options ...string) string { return options[rand.IntN(len(options))] }

func randomCronField(f cronField) string {
	switch rand.IntN(9) {
	case 0, 1:
		return "*"
	case 2:
		return fmt.Sprintf("*/%d", rand.IntN(5))
	}
	text := func(v int) string {
		if i := v - f.min; i < len(f.names) && rand.IntN(3) == 0 {
			return f.names[i]
		}
		return strconv.Itoa(v)
	}
	var items []string
	for range 1 + rand.IntN(3) {
		lo := f.min + rand.IntN(f.max-f.min+1)
		hi := lo + rand.IntN(f.max-lo+1)
		switch rand.IntN(40) {
		case 0:
			hi = f.max + 1
		case 1:
			lo, hi = hi, lo
		case 2, 3, 4, 5, 6, 7, 8, 9:
			lo, hi = f.min, f.max
		}
		step := "/" + strconv.Itoa(1+rand.IntN(4))
		switch rand.IntN(20) {
		case 0:
			items = append(items, pick("", "x", "1-", "-1", "1//2", "1/", "1-2-3", "*-3", "+1", "1/+2"))
		case 1, 2, 3, 4:
			items = append(items, text(lo)+step)
		case 5, 6, 7, 8:
			items = append(items, text(lo)+"-"+text(hi)+step)
		case 9, 10, 11, 12:
			items = append(items, text(lo)+"-"+text(hi))
		default:
			items = append(items, text(lo))
		}
	}
	return strings.Join(items, ",")
}

func TestCronMatchesSpec(t *testing.T) {
	var exprs []string
	for range 50_000 {
		fields := []string{"0", "9"}
		if rand.IntN(3) == 0 {
			fields = []string{randomCronField(cronFields[0]), randomCronField(cronFields[1])}
		}
		for _, f := range cronFields[2:] {
			fields = append(fields, randomCronField(f))
		}
		exprs = append(exprs, strings.Join(fields, " "))
	}
	accepted := 0
	for i, want := range askSpec(t, "cron", exprs) {
		got := "reject"
		if c, err := parseCron(exprs[i]); err == nil {
			accepted++
			var entries []string
			for _, e := range c.calendarEntries() {
				var keys []string
				for _, k := range e {
					keys = append(keys, fmt.Sprintf("%s=%d", k.name, k.value))
				}
				entries = append(entries, strings.Join(keys, ","))
			}
			got = strings.Join(entries, ";")
		}
		if got != want {
			t.Fatalf("%q\n got %s\nwant %s", exprs[i], got, want)
		}
	}
	t.Logf("%d expressions, %d accepted", len(exprs), accepted)
}

// lifecycleSim runs the real CLI and runner on the scripts that
// lean/LaunchJob/LifecycleText.lean describes. It is also their launchd.
type lifecycleSim struct {
	t             *testing.T
	app           *App
	runner        *Runner
	hold          string // while this file exists, the job's command does not end
	plist, loaded bool
	added         int
	onAsk         func() // runs once, before the next Unload or Loaded
	load          string // what happens to the next Load
	how           string // how the current runner ends
}

func newLifecycleSim(t *testing.T) *lifecycleSim {
	store := &Store{t.TempDir()}
	s := &lifecycleSim{t: t, hold: filepath.Join(t.TempDir(), "hold")}
	s.app = &App{store: store, launchd: s, executable: "/usr/local/bin/launchjob", out: io.Discard}
	s.runner = &Runner{store: store, launchd: s, stop: make(chan os.Signal, 1), notify: func(string, string) error {
		if s.how == "crash" {
			panic(killed{})
		}
		return nil
	}}
	return s
}

// killed is the panic that stands for a process dying.
type killed struct{}

func survive(f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(killed); !ok {
				panic(r)
			}
			err = errors.New("killed")
		}
	}()
	return f()
}

func (s *lifecycleSim) Load(string, []byte) error {
	how := s.load
	s.load = "ok"
	if how == "die" {
		panic(killed{})
	}
	s.plist, s.loaded = how == "ok", how == "ok"
	if how == "fail" {
		return errors.New("refused")
	}
	return nil
}

func (s *lifecycleSim) asked() {
	if f := s.onAsk; f != nil {
		s.onAsk = nil
		f()
	}
}

func (s *lifecycleSim) Unload(string) error {
	s.asked()
	s.plist, s.loaded = false, false
	return nil
}

func (s *lifecycleSim) Retire(string) error {
	s.plist = false
	if s.how == "stuck" {
		return errors.New("bootout failed")
	}
	s.loaded = false
	return nil
}

func (s *lifecycleSim) Loaded(string) bool {
	s.asked()
	return s.loaded
}

func (s *lifecycleSim) Start(string) error {
	if s.loaded {
		_ = survive(func() error { return s.runner.Exec("j") })
	}
	return nil
}

// interrupt makes the next command wait for the SIGTERM it also sends. The returned
// function undoes both, in case no command started.
func (s *lifecycleSim) interrupt() (undo func()) {
	s.must(os.WriteFile(s.hold, nil, 0o600))
	s.runner.stop <- syscall.SIGTERM
	return func() {
		s.must(os.Remove(s.hold))
		select {
		case <-s.runner.stop:
		default:
		}
	}
}

// tick lets launchd start the runner once.
func (s *lifecycleSim) tick(how string) error {
	s.how = how
	defer func() { s.how = "ok" }()
	runs := filepath.Join(s.app.store.jobDir("j"), "runs")
	switch how {
	case "interrupt":
		defer s.interrupt()()
	case "norun": // no run can be created
		moved := os.Rename(runs, runs+".saved") == nil
		if os.WriteFile(runs, nil, 0o600) == nil {
			defer func() {
				s.must(os.Remove(runs))
				if moved {
					s.must(os.Rename(runs+".saved", runs))
				}
			}()
		}
	}
	return s.Start("j")
}

func (s *lifecycleSim) must(err error) {
	if err != nil {
		s.t.Helper()
		s.t.Fatal(err)
	}
}

func (s *lifecycleSim) do(line string) error {
	w := strings.Fields(line)
	race := func(how string) {
		if how != "-" {
			s.onAsk = func() { _ = s.tick(how) }
		}
	}
	cli := func(args ...string) error {
		defer func() { s.onAsk = nil }()
		return survive(func() error { return s.app.dispatch(args) })
	}
	s.load = "ok"
	switch w[0] {
	case "add":
		race(w[3])
		s.load = w[2]
		schedule := []string{"--cron", "0 9 * * *"}
		if w[1] == "at" {
			schedule = []string{"--at", "+2h"}
		}
		args := append([]string{"add", "j", "--notify", "always"}, schedule...)
		args = append(args, "--", "/bin/sh", "-c", `[ ! -e "$0" ] || exec sleep 60`, s.hold, strconv.Itoa(s.added))
		s.added++
		return cli(args...)
	case "resume":
		race(w[2])
		s.load = w[1]
		return cli("resume", "j")
	case "pause", "rm":
		race(w[1])
		return cli(w[0], "j")
	case "run":
		if w[1] == "interrupt" {
			defer s.interrupt()()
		}
		s.how = w[1]
		defer func() { s.how = "ok" }()
		return cli("run", "j")
	case "tick":
		return s.tick(w[1])
	case "time":
		if j, err := s.app.store.loadJob("j"); err == nil && j.Schedule.At != nil {
			at := time.Now().Add(-time.Minute)
			if w[1] == "early" { // such as after a time zone change
				at = time.Now().Add(2 * time.Hour)
			}
			j.Schedule.At = &at
			s.must(s.app.store.saveJob(j))
		}
	case "reboot":
		s.loaded = s.plist
	}
	return nil
}

func (s *lifecycleSim) describe(ok bool) string {
	job, scheduled, manual := "no job", 0, 0
	if j, err := s.app.store.loadJob("j"); err == nil {
		job = fmt.Sprintf("job %s %s", j.Command[len(j.Command)-1], j.State)
		runs, err := s.app.store.runs("j", 0)
		s.must(err)
		for _, r := range runs {
			if r.Trigger == triggerManual {
				manual++
			} else {
				scheduled++
			}
		}
	}
	return fmt.Sprintf("ok=%t %s loaded=%t scheduled=%d manual=%d", ok, job, s.loaded, scheduled, manual)
}

func randomLifecycleLine() string {
	ends := func() string { return pick("ok", "ok", "interrupt", "crash", "norun", "stuck") }
	race := func() string { return pick("-", ends()) }
	load := func() string { return pick("ok", "ok", "fail", "die") }
	switch rand.IntN(14) {
	case 0, 1:
		return "add at " + load() + " " + race()
	case 2:
		return "add cron " + load() + " " + race()
	case 3, 4:
		return "resume " + load() + " " + race()
	case 5, 6:
		return "pause " + race()
	case 7:
		return "rm " + race()
	case 8:
		return "run " + pick("ok", "ok", "interrupt")
	case 9, 10:
		return "time " + pick("due", "due", "due", "early")
	case 11:
		return "reboot"
	}
	return "tick " + ends()
}

func TestLifecycleMatchesSpec(t *testing.T) {
	t.Setenv(agentRunEnv, "")
	const scripts, length = 400, 30 // fewer than keepRuns runs each
	var lines []string
	for range scripts {
		for range length {
			lines = append(lines, randomLifecycleLine())
		}
		lines = append(lines, "")
	}
	want := askSpec(t, "lifecycle", lines)
	t.Run("scripts", func(t *testing.T) {
		for i := range scripts {
			from := i * (length + 1)
			script, want := lines[from:from+length], want[from:from+length]
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				s := newLifecycleSim(t)
				for n, line := range script {
					err := s.do(line)
					if got := s.describe(err == nil); got != want[n] {
						t.Fatalf("after\n%s\n got %s (%v)\nwant %s", strings.Join(script[:n+1], "\n"), got, err, want[n])
					}
				}
			})
		}
	})
}
