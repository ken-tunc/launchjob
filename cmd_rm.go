package main

import (
	"fmt"
	"os"
)

func (a *App) remove(args []string) error {
	name, err := a.parse(newFlags("rm"), args)
	if err != nil {
		return err
	}
	if err := a.checkNotSelf(name); err != nil {
		return err
	}
	_, unlock, err := a.lockAndLoad(name)
	if err != nil {
		return err
	}
	defer unlock()
	if err := a.launchd.Unload(name); err != nil {
		return err
	}
	if err := os.RemoveAll(a.store.jobDir(name)); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(map[string]string{"removed": name})
	}
	fmt.Fprintf(a.out, "removed %s and its history\n", name)
	return nil
}
