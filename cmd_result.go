package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func (a *App) result(args []string) error {
	fs := newFlags("result")
	id := fs.String("run", "", "")
	job, err := a.parseJob(fs, args)
	if err != nil {
		return err
	}
	if job.Claude == nil {
		return fmt.Errorf("job %q is not a --claude job; use `launchjob logs %s`", job.Name, job.Name)
	}
	r, err := a.pickRun(job.Name, *id)
	if err != nil {
		return err
	}
	if r.Status == statusRunning {
		return fmt.Errorf("run %s is still running; --run reads an earlier one", r.ID)
	}
	b, err := os.ReadFile(filepath.Join(a.store.runDir(job.Name, r.ID), "result.md"))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("run %s has no result: %s (%s)", r.ID, r.Status, r.Error)
	}
	if err != nil {
		return err
	}
	if a.json {
		return a.printJSON(struct {
			*Run
			Result string `json:"result"`
		}{r, string(b)})
	}
	if _, err := io.WriteString(a.out, string(b)); err != nil {
		return err
	}
	if r.Claude != nil {
		fmt.Fprintf(a.out, "\n(%s; continue with: cd %s && claude --resume %s)\n",
			r.StartedAt.Local().Format("2006-01-02 15:04"), shellQuote(job.Cwd), r.Claude.SessionID)
	}
	return nil
}

// shellQuote makes s one word in a shell command.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
