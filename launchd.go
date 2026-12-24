package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const labelPrefix = "com.launchjob."

// exitTimeOut is how long launchd waits after SIGTERM before killing the
// runner. It must exceed killGrace so that the runner can record the outcome.
const exitTimeOut = 30

// Launchd is the part of launchctl that launchjob needs.
type Launchd interface {
	Load(name string, plist []byte) error
	Unload(name string) error
	// Loaded reports whether launchd has the job and is going to keep it. A job without
	// a plist is being unloaded, or will be gone after the next login.
	Loaded(name string) bool
	Start(name string) error
	// Retire unloads a job from inside its own runner. launchd terminates the
	// caller as part of it, so it must be the last thing the runner does.
	Retire(name string) error
}

type launchctl struct{ agentsDir string }

func newLaunchctl() (Launchd, error) {
	if runtime.GOOS != "darwin" {
		return nil, errors.New("launchjob needs launchd, so it only works on macOS")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return &launchctl{filepath.Join(home, "Library", "LaunchAgents")}, nil
}

func (l *launchctl) domain() string            { return fmt.Sprintf("gui/%d", os.Getuid()) }
func (l *launchctl) target(name string) string { return l.domain() + "/" + labelPrefix + name }
func (l *launchctl) plist(name string) string {
	return filepath.Join(l.agentsDir, labelPrefix+name+".plist")
}

func (l *launchctl) run(args ...string) error {
	out, err := exec.Command("/bin/launchctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("launchctl %s: %w: %s", args[0], err, bytes.TrimSpace(out))
	}
	return nil
}

func (l *launchctl) Load(name string, plist []byte) error {
	if err := l.Unload(name); err != nil {
		return err
	}
	if err := os.MkdirAll(l.agentsDir, 0o755); err != nil {
		return err
	}
	// After a failure, no plist may be left for launchd to load at login.
	if err := writeFile(l.plist(name), plist); err != nil {
		return errors.Join(err, l.removePlist(name))
	}
	// Bootstrapping a label that was ever disabled fails, so enable it first.
	if err := l.run("enable", l.target(name)); err != nil {
		return errors.Join(err, l.removePlist(name))
	}
	// Right after a bootout, bootstrap can fail briefly with error 5.
	var err error
	for range 5 {
		if err = l.run("bootstrap", l.domain(), l.plist(name)); err == nil {
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return errors.Join(err, l.removePlist(name))
}

func (l *launchctl) removePlist(name string) error {
	if err := os.Remove(l.plist(name)); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (l *launchctl) Unload(name string) error {
	if err := l.removePlist(name); err != nil {
		return err
	}
	if !l.known(name) {
		return nil
	}
	err := l.run("bootout", l.target(name))
	// bootout can return before a running job has exited.
	deadline := time.Now().Add((exitTimeOut + 10) * time.Second)
	for l.known(name) {
		if time.Now().After(deadline) {
			return errors.Join(fmt.Errorf("job %q did not unload", name), err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

// known reports whether launchd has the job, even if it is being unloaded.
func (l *launchctl) known(name string) bool { return l.run("print", l.target(name)) == nil }

func (l *launchctl) Loaded(name string) bool {
	_, err := os.Stat(l.plist(name))
	return err == nil && l.known(name)
}

func (l *launchctl) Start(name string) error { return l.run("kickstart", l.target(name)) }

func (l *launchctl) Retire(name string) error {
	if err := l.removePlist(name); err != nil {
		return err
	}
	return l.run("bootout", l.target(name))
}

// buildPlist renders the LaunchAgent that starts the runner for a job.
func buildPlist(j *Job, executable, root, logFile string) ([]byte, error) {
	var b strings.Builder
	esc := func(s string) string {
		var e strings.Builder
		_ = xml.EscapeText(&e, []byte(s))
		return e.String()
	}
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
`)
	fmt.Fprintf(&b, "\t<key>Label</key>\n\t<string>%s</string>\n", esc(labelPrefix+j.Name))
	b.WriteString("\t<key>ProgramArguments</key>\n\t<array>\n")
	for _, a := range []string{executable, execCommand, j.Name} {
		fmt.Fprintf(&b, "\t\t<string>%s</string>\n", esc(a))
	}
	b.WriteString("\t</array>\n")
	fmt.Fprintf(&b, "\t<key>EnvironmentVariables</key>\n\t<dict>\n\t\t<key>LAUNCHJOB_HOME</key>\n\t\t<string>%s</string>\n\t</dict>\n", esc(root))
	for _, k := range []string{"StandardOutPath", "StandardErrorPath"} {
		fmt.Fprintf(&b, "\t<key>%s</key>\n\t<string>%s</string>\n", k, esc(logFile))
	}
	fmt.Fprintf(&b, "\t<key>ExitTimeOut</key>\n\t<integer>%d</integer>\n", exitTimeOut)

	s := j.Schedule
	var entries [][]calendarKey
	switch {
	case s.Cron != "":
		c, err := parseCron(s.Cron)
		if err != nil {
			return nil, err
		}
		entries = c.calendarEntries()
	case s.At != nil:
		at := s.atLocal()
		entries = [][]calendarKey{{{"Month", int(at.Month())}, {"Day", at.Day()}, {"Hour", at.Hour()}, {"Minute", at.Minute()}}}
		// Catches up at login if the Mac was off at the scheduled time. The
		// runner exits at once when the job is not due yet.
		b.WriteString("\t<key>RunAtLoad</key>\n\t<true/>\n")
	default:
		fmt.Fprintf(&b, "\t<key>StartInterval</key>\n\t<integer>%d</integer>\n", s.EverySeconds)
	}
	if entries != nil {
		b.WriteString("\t<key>StartCalendarInterval</key>\n\t<array>\n")
		for _, e := range entries {
			b.WriteString("\t\t<dict>\n")
			for _, k := range e {
				fmt.Fprintf(&b, "\t\t\t<key>%s</key>\n\t\t\t<integer>%d</integer>\n", k.name, k.value)
			}
			b.WriteString("\t\t</dict>\n")
		}
		b.WriteString("\t</array>\n")
	}
	b.WriteString("</dict>\n</plist>\n")
	return []byte(b.String()), nil
}
