package main

import (
	"fmt"
	"text/tabwriter"
)

func (a *App) list(args []string) error {
	if _, err := a.parse(newFlags("list"), args); err != nil {
		return err
	}
	jobs, err := a.store.jobs()
	if err != nil {
		return err
	}
	views := []*jobView{}
	for _, j := range jobs {
		v, err := a.view(j)
		if err != nil {
			return err
		}
		views = append(views, v)
	}
	if a.json {
		return a.printJSON(views)
	}
	if len(views) == 0 {
		fmt.Fprintln(a.out, "no jobs")
		return nil
	}
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tSTATE\tSCHEDULE\tNEXT\tLAST")
	for _, v := range views {
		state := v.State
		if state == stateActive && !v.Loaded {
			state = "not loaded"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", v.Name, state, v.ScheduleText, formatTime(v.NextRun), v.LastRun.summary())
	}
	return w.Flush()
}
