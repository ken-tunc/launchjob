package main

const defaultLogLines = 200

func (a *App) logs(args []string) error {
	fs := newFlags("logs")
	id := fs.String("run", "", "")
	lines := fs.Int("lines", defaultLogLines, "")
	job, err := a.parseJob(fs, args)
	if err != nil {
		return err
	}
	r, err := a.pickRun(job.Name, *id)
	if err != nil {
		return err
	}
	return a.showOutput(job, r, *lines)
}
