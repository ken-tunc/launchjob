package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"
	"time"
)

// runIDFormat makes run IDs sort by time.
const runIDFormat = "20060102T150405.000Z"

// lockTimeout is how long a command waits for another one that is changing the same
// job. Stopping a running job can take the other one exitTimeOut and a little more.
var lockTimeout = time.Minute

// keepRuns is how many runs are kept per job.
const keepRuns = 50

const (
	stateActive    = "active"
	statePaused    = "paused"
	stateCompleted = "completed" // a one-shot job that has run

	statusRunning     = "running"
	statusSucceeded   = "succeeded"
	statusFailed      = "failed"
	statusTimedOut    = "timed_out"
	statusInterrupted = "interrupted" // stopped from outside, or the Mac went down

	triggerSchedule = "schedule"
	triggerManual   = "manual"
)

// Job is the registration, stored as job.json. The plist is derived from it.
type Job struct {
	Name           string            `json:"name"`
	State          string            `json:"state"`
	Schedule       Schedule          `json:"schedule"`
	Command        []string          `json:"command,omitempty"`
	Claude         *ClaudeOptions    `json:"claude,omitempty"`
	Cwd            string            `json:"cwd"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds"` // 0 means no limit
	Notify         string            `json:"notify"`
	CreatedAt      time.Time         `json:"created_at"`
}

// Run is one execution, stored as runs/<id>/run.json.
type Run struct {
	ID              string     `json:"id"`
	Trigger         string     `json:"trigger"`
	RequestID       string     `json:"request_id,omitempty"`
	Status          string     `json:"status"`
	StartedAt       time.Time  `json:"started_at"`
	FinishedAt      *time.Time `json:"finished_at,omitempty"`
	DurationSeconds float64    `json:"duration_seconds,omitempty"`
	ExitCode        *int       `json:"exit_code,omitempty"`
	Error           string     `json:"error,omitempty"`
	Hint            string     `json:"hint,omitempty"` // worked out when read, never stored
	Claude          *ClaudeRun `json:"claude,omitempty"`
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func checkName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("invalid job name %q: use lowercase letters, digits, - and _ (up to 64)", name)
	}
	return nil
}

// Store is the on-disk state under ~/.launchjob.
type Store struct{ root string }

func openStore() (*Store, error) {
	root := os.Getenv("LAUNCHJOB_HOME")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		root = filepath.Join(home, ".launchjob")
	}
	root, err := filepath.Abs(root)
	return &Store{root}, err
}

func (s *Store) jobDir(name string) string  { return filepath.Join(s.root, "jobs", name) }
func (s *Store) jobFile(name string) string { return filepath.Join(s.jobDir(name), "job.json") }
func (s *Store) runnerLog(name string) string {
	return filepath.Join(s.jobDir(name), "runner.log")
}
func (s *Store) runDir(name, id string) string {
	return filepath.Join(s.jobDir(name), "runs", id)
}
func (s *Store) requestFile(name string) string {
	return filepath.Join(s.jobDir(name), "run-request")
}

// lockFile is outside the job's directory, which rm deletes: a lock on a deleted file
// would not stop a command that creates the file again. So it is never deleted.
func (s *Store) lockFile(name string) string {
	return filepath.Join(s.root, "locks", name)
}

// lockJob makes commands that change the same job take turns. The caller must read the
// job again afterwards, because the command before it may have changed it. The lock
// also ends when the process dies. The runner does not use it, because commands that
// hold the lock wait for the runner to exit.
func (s *Store) lockJob(name string) (unlock func(), err error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(s.lockFile(name)), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(s.lockFile(name), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(lockTimeout)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return nil, fmt.Errorf("cannot lock job %q: %w", name, err)
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, fmt.Errorf("another launchjob command has been changing job %q for %s; try again later", name, lockTimeout)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (s *Store) loadJob(name string) (*Job, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	var j Job
	err := readJSON(s.jobFile(name), &j)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("no job named %q (see `launchjob list`)", name)
	}
	if j.Claude != nil && j.Claude.PermissionMode == "" {
		j.Claude.PermissionMode = modeDontAsk // saved before there was a choice
	}
	return &j, err
}

func (s *Store) saveJob(j *Job) error { return writeJSON(s.jobFile(j.Name), j) }

func (s *Store) jobs() ([]*Job, error) {
	entries, err := os.ReadDir(filepath.Join(s.root, "jobs"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var out []*Job
	for _, e := range entries {
		if _, err := os.Stat(s.jobFile(e.Name())); err != nil {
			continue
		}
		j, err := s.loadJob(e.Name())
		if err != nil {
			if _, statErr := os.Stat(s.jobFile(e.Name())); errors.Is(statErr, fs.ErrNotExist) {
				continue // deleted since the check above
			}
			return nil, err
		}
		out = append(out, j)
	}
	return out, nil
}

// createRun makes the run directory and locks it. The lock lives as long as the
// runner process, which is how readers tell a live run from an abandoned one.
func (s *Store) createRun(name string) (id string, lock *os.File, err error) {
	if err := os.MkdirAll(filepath.Join(s.jobDir(name), "runs"), 0o700); err != nil {
		return "", nil, err
	}
	for {
		ids, err := s.runIDs(name)
		if err != nil {
			return "", nil, err
		}
		at := time.Now().UTC()
		// IDs must sort by age, also when the clock was set back.
		if len(ids) > 0 {
			// A name that is not a run ID gives the zero time, which changes nothing.
			if last, _ := time.Parse(runIDFormat, ids[0]); !at.After(last) {
				at = last.Add(time.Millisecond)
			}
		}
		id = at.Format(runIDFormat)
		err = os.Mkdir(s.runDir(name, id), 0o700)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", nil, err
		}
		time.Sleep(time.Millisecond)
	}
	lock, err = os.OpenFile(filepath.Join(s.runDir(name, id), "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return "", nil, err
	}
	return id, lock, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
}

// runnerAlive reports whether the runner of a run still exists. It outlives the
// run itself for as long as the notification takes.
func (s *Store) runnerAlive(name, id string) bool {
	return locked(filepath.Join(s.runDir(name, id), "lock"))
}

func (s *Store) saveRun(name string, r *Run) error {
	return writeJSON(filepath.Join(s.runDir(name, r.ID), "run.json"), r)
}

func (s *Store) loadRun(name, id string) (*Run, error) {
	if id != filepath.Base(id) || id == ".." || id == "." {
		return nil, fmt.Errorf("invalid run id %q", id)
	}
	var r Run
	file := filepath.Join(s.runDir(name, id), "run.json")
	err := readJSON(file, &r)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("job %q has no run %q", name, id)
	}
	if err != nil {
		return nil, err
	}
	if r.Status == statusRunning && !s.runnerAlive(name, id) {
		// The runner may have finished between the read and the lock check.
		if err := readJSON(file, &r); err != nil {
			return nil, err
		}
		if r.Status == statusRunning {
			r.Status = statusInterrupted
			r.Error = "the runner stopped without recording a result (crash, forced kill or power loss)"
		}
	}
	if r.Status == statusRunning {
		elapsed := time.Since(r.StartedAt)
		r.DurationSeconds = elapsed.Round(time.Millisecond).Seconds()
		if elapsed >= silentAfter && s.silent(name, id) {
			r.Hint = silentHint
			if r.Claude != nil {
				r.Hint = silentClaudeHint
			}
		}
	}
	return &r, nil
}

// silentAfter is how long a run may print nothing before readers get a hint.
const silentAfter = time.Minute

const (
	silentHint       = "no output yet; if this is unexpected, macOS may be waiting for someone to answer a permission dialog on the screen"
	silentClaudeHint = "no output yet, which is normal until a --claude job ends; if it takes unexpectedly long, macOS may be waiting for someone to answer a permission dialog on the screen"
)

// silent reports whether a run has printed nothing so far.
func (s *Store) silent(name, id string) bool {
	for _, file := range []string{"stdout.log", "stderr.log"} {
		if info, err := os.Stat(filepath.Join(s.runDir(name, id), file)); err == nil && info.Size() > 0 {
			return false
		}
	}
	return true
}

// runs returns up to limit runs, newest first. A limit of 0 returns all.
func (s *Store) runs(name string, limit int) ([]*Run, error) {
	ids, err := s.runIDs(name)
	if err != nil {
		return nil, err
	}
	var out []*Run
	for _, id := range ids {
		if limit > 0 && len(out) == limit {
			break
		}
		if _, err := os.Stat(filepath.Join(s.runDir(name, id), "run.json")); err != nil {
			continue // being created or pruned
		}
		r, err := s.loadRun(name, id)
		if err != nil {
			if _, statErr := os.Stat(filepath.Join(s.runDir(name, id), "run.json")); errors.Is(statErr, fs.ErrNotExist) {
				continue // deleted since the check above
			}
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func (s *Store) latestRun(name string) (*Run, error) {
	runs, err := s.runs(name, 1)
	if err != nil || len(runs) == 0 {
		return nil, err
	}
	return runs[0], nil
}

func (s *Store) runIDs(name string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.jobDir(name), "runs"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		ids = append(ids, e.Name())
	}
	slices.Reverse(ids)
	return ids, nil
}

func (s *Store) prune(name string) error {
	ids, err := s.runIDs(name)
	if err != nil {
		return err
	}
	for i, id := range ids {
		if i >= keepRuns {
			err = errors.Join(err, os.RemoveAll(s.runDir(name, id)))
		}
	}
	return err
}

func locked(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, append(b, '\n'))
}

// writeFile replaces path atomically and durably: a one-shot job recorded as
// completed must stay completed after a power loss. Files are private because
// prompts and environment values may be sensitive.
func writeFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	err = dir.Sync()
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP) {
		err = nil // some file systems, such as network mounts, cannot sync a directory
	}
	return errors.Join(err, dir.Close())
}
