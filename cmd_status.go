package main

func (a *App) status(args []string) error {
	job, err := a.parseJob(newFlags("status"), args)
	if err != nil {
		return err
	}
	return a.show(job)
}
