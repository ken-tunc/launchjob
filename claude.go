package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const defaultMaxTurns = 50

// readOnlyTools are always approved when no tools are named. Bash is available
// too, but only for the commands Claude Code itself classes as read-only, such
// as `git log`; everything else is denied by the dontAsk mode.
var readOnlyTools = []string{"Read", "Glob", "Grep"}

// ClaudeOptions describes a job that runs `claude -p`.
type ClaudeOptions struct {
	Path         string   `json:"path"`
	Prompt       string   `json:"prompt"`
	AllowTools   []string `json:"allow_tools,omitempty"` // empty means read-only, unless Unrestricted
	Unrestricted bool     `json:"unrestricted,omitempty"`
	MaxTurns     int      `json:"max_turns"`
	MaxBudgetUSD float64  `json:"max_budget_usd,omitempty"`
	Model        string   `json:"model,omitempty"`
}

// ClaudeRun is what a finished agent run reported.
type ClaudeRun struct {
	SessionID   string   `json:"session_id"`
	NumTurns    int      `json:"num_turns,omitempty"`
	CostUSD     float64  `json:"cost_usd,omitempty"`
	DeniedTools []string `json:"denied_tools,omitempty"`
}

func (c *ClaudeOptions) args(sessionID string) []string {
	args := []string{
		"-p",
		"--output-format", "json",
		"--session-id", sessionID,
		// Nobody is there to answer, so deny whatever would prompt.
		"--permission-mode", "dontAsk",
		"--permission-prompts", "none",
		"--max-turns", strconv.Itoa(c.MaxTurns),
	}
	if c.MaxBudgetUSD > 0 {
		args = append(args, "--max-budget-usd", strconv.FormatFloat(c.MaxBudgetUSD, 'f', -1, 64))
	}
	if c.Model != "" {
		args = append(args, "--model", c.Model)
	}
	args = append(args, c.permissionArgs()...)
	return append(args, "--", c.Prompt)
}

// permissionArgs says what the agent may use. It ends with a list, so another
// flag or "--" must follow.
func (c *ClaudeOptions) permissionArgs() []string {
	if c.Unrestricted {
		// The settings files decide, and AllowTools adds to them. Without it,
		// name no tools: a bare Read would open every file on the Mac, while
		// the working directory is readable anyway.
		if len(c.AllowTools) == 0 {
			return nil
		}
		return append([]string{"--allowedTools"}, c.AllowTools...)
	}
	allowed, tools := readOnlyTools, append(slices.Clone(readOnlyTools), "Bash")
	mcp := false
	if len(c.AllowTools) > 0 {
		allowed, tools = c.AllowTools, nil
		for _, rule := range c.AllowTools {
			tool, _, _ := strings.Cut(rule, "(")
			if strings.HasPrefix(tool, "mcp__") {
				mcp = true
			} else if !slices.Contains(tools, tool) {
				tools = append(tools, tool)
			}
		}
	}
	args := []string{
		// Ignore settings files, so that allow rules and hooks set up for
		// interactive use do not widen what an unattended run may do.
		"--restricted",
		"--tools", strings.Join(tools, ","),
	}
	if !mcp {
		args = append(args, "--strict-mcp-config")
	}
	args = append(args, "--allowedTools")
	return append(args, allowed...)
}

// parseClaudeOutput reads the JSON that `claude -p` printed. The error is the
// failure Claude reported, which can come with exit code 0.
func parseClaudeOutput(out []byte, run *ClaudeRun) (answer string, err error) {
	out = resultMessage(out)
	var v struct {
		Subtype           string   `json:"subtype"`
		IsError           bool     `json:"is_error"`
		Result            string   `json:"result"`
		EarlierResults    []string `json:"earlier_results"`
		Errors            []string `json:"errors"`
		SessionID         string   `json:"session_id"`
		NumTurns          int      `json:"num_turns"`
		TotalCostUSD      float64  `json:"total_cost_usd"`
		PermissionDenials []struct {
			ToolName string `json:"tool_name"`
		} `json:"permission_denials"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return "", errors.New("claude did not print a JSON result")
	}
	if v.SessionID != "" {
		run.SessionID = v.SessionID
	}
	run.NumTurns, run.CostUSD = v.NumTurns, v.TotalCostUSD
	for _, d := range v.PermissionDenials {
		if !slices.Contains(run.DeniedTools, d.ToolName) {
			run.DeniedTools = append(run.DeniedTools, d.ToolName)
		}
	}
	switch {
	case v.Subtype == "error_max_turns":
		return "", errors.New("claude reached --max-turns before finishing")
	case v.Subtype == "error_max_budget_usd":
		return "", errors.New("claude reached --max-budget-usd before finishing")
	case v.IsError || v.Subtype != "success":
		msg := v.Result
		if msg == "" {
			msg = strings.Join(append([]string{v.Subtype}, v.Errors...), ": ")
		}
		return "", fmt.Errorf("claude: %s", msg)
	}
	return strings.Join(append(v.EarlierResults, v.Result), "\n\n"), nil
}

// resultMessage returns the result object. Claude prints it on its own, or as
// part of an array of all messages when the user turned on the verbose setting,
// which --restricted does not ignore.
func resultMessage(out []byte) []byte {
	var messages []json.RawMessage
	if json.Unmarshal(out, &messages) != nil {
		return out
	}
	for _, m := range slices.Backward(messages) {
		var v struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(m, &v) == nil && v.Type == "result" {
			return m
		}
	}
	return out
}

// splitTools splits a comma-separated list, leaving commas inside parentheses.
func splitTools(s string) []string {
	var out []string
	depth, start := 0, 0
	add := func(end int) {
		if t := strings.TrimSpace(s[start:end]); t != "" {
			out = append(out, t)
		}
	}
	for i, r := range s {
		switch {
		case r == '(':
			depth++
		case r == ')':
			depth--
		case r == ',' && depth == 0:
			add(i)
			start = i + 1
		}
	}
	add(len(s))
	return out
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
