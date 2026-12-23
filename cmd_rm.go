package main

import (
	"fmt"
	"os"
)

func (a *App) remove(args []string) error {
	job, err := a.parseJob(newFlags("rm"), args)
	if err != nil {
		return err
	}
	if err := a.checkNotSelf(job.Name); err != nil {
		return err
	}
	if err := a.launchd.Unload(job.Name); err != nil {
		return err
	}
	if err := os.RemoveAll(a.store.jobDir(job.Name)); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(map[string]string{"removed": job.Name})
	}
	fmt.Fprintf(a.out, "removed %s and its history\n", job.Name)
	return nil
}
