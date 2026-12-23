package main

import (
	_ "embed"
	"io"
)

// skill is the guide for agents. It ships in the binary so that it always
// matches the installed version.
//
//go:embed skills/launchjob/SKILL.md
var skill string

func (a *App) skill(args []string) error {
	if _, err := a.parse(newFlags("skill"), args); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(map[string]string{"skill": skill})
	}
	_, err := io.WriteString(a.out, skill)
	return err
}
