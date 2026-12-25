package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

const defaultMaxTurns = 50

// Claude Code's permission modes that a job can use. Neither ever waits for an
// answer.
const (
	modeDontAsk = "dontAsk" // deny what no rule allows
	modeAuto    = "auto"    // let Claude Code's automated check decide on it
)

// readOnlyTools are always approved when no tools are named. Bash is available
// too, but only for the commands Claude Code itself classes as read-only, such
// as `git log`; everything else is denied by the dontAsk mode.
var readOnlyTools = []string{"Read", "Glob", "Grep"}

// ClaudeOptions describes a job that runs `claude -p`.
type ClaudeOptions struct {
	Path         string   `json:"path"`
	Prompt       string   `json:"prompt"`
	AllowTools   []string `json:"allow_tools,omitempty"` // empty means read-only, unless Unrestricted
	DenyTools    []string `json:"deny_tools,omitempty"`  // these win over any allow rule
	Unrestricted bool     `json:"unrestricted,omitempty"`
	NoMCP        bool     `json:"no_mcp,omitempty"`
	MaxTurns     int      `json:"max_turns"`
	MaxBudgetUSD float64  `json:"max_budget_usd,omitempty"`
	Model        string   `json:"model,omitempty"`
	// PermissionMode is modeDontAsk or modeAuto. loadJob fills it in for jobs
	// from before it existed.
	PermissionMode string `json:"permission_mode"`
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
		"--permission-mode", c.PermissionMode,
		// Nobody is there to answer, so deny whatever would prompt.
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

// check refuses options that do not fit together.
func (c *ClaudeOptions) check() error {
	if c.NoMCP && slices.ContainsFunc(c.AllowTools, isMCP) {
		return usagef("--no-mcp leaves out the MCP servers whose tools --allow-tools names; give only one of them (--no-mcp=false undoes it)")
	}
	return c.checkMode()
}

// checkMode refuses auto for a job that is read-only by default: the check could
// approve commands that write, which nobody asked for.
func (c *ClaudeOptions) checkMode() error {
	switch c.PermissionMode {
	case modeDontAsk:
		return nil
	case modeAuto:
		if len(c.AllowTools) > 0 || c.Unrestricted {
			return nil
		}
		return usagef("--permission-mode auto can approve more than reading, so name the tools with --allow-tools, such as \"Read,Bash\", or use --unrestricted")
	}
	return usagef("--permission-mode must be %s or %s", modeDontAsk, modeAuto)
}

// permissionArgs says what the agent may use. It can end with a list, so another
// flag or "--" must follow.
func (c *ClaudeOptions) permissionArgs() []string {
	var args []string
	if len(c.DenyTools) > 0 {
		args = append([]string{"--disallowedTools"}, c.DenyTools...)
	}
	if c.Unrestricted {
		if c.NoMCP {
			args = append(args, "--strict-mcp-config")
		}
		// The settings files decide, and AllowTools adds to them. Without it,
		// name no tools: a bare Read would open every file on the Mac, while
		// the working directory is readable anyway.
		return append(args, c.allowArgs(c.AllowTools)...)
	}
	allowed, tools := readOnlyTools, append(slices.Clone(readOnlyTools), "Bash")
	mcp := false
	if len(c.AllowTools) > 0 {
		allowed, tools = c.AllowTools, nil
		for _, rule := range c.AllowTools {
			tool, _, _ := strings.Cut(rule, "(")
			if isMCP(rule) {
				mcp = true
			} else if !slices.Contains(tools, tool) {
				tools = append(tools, tool)
			}
		}
	}
	// Ignore settings files, so that allow rules and hooks set up for interactive
	// use do not widen what an unattended run may do.
	args = append(args, "--restricted", "--tools", strings.Join(tools, ","))
	if !mcp {
		args = append(args, "--strict-mcp-config")
	}
	return append(args, c.allowArgs(allowed)...)
}

func isMCP(rule string) bool { return strings.HasPrefix(rule, "mcp__") }

// allowArgs approves the rules in advance.
func (c *ClaudeOptions) allowArgs(rules []string) []string {
	if c.PermissionMode == modeAuto {
		// Auto mode ignores these rules, to check each command instead. But where
		// it is not available, such as with an old model, Claude Code falls back
		// to a mode in which they would approve every command unchecked.
		rules = slices.DeleteFunc(slices.Clone(rules), allowsEveryCommand)
	}
	if len(rules) == 0 {
		return nil
	}
	return append([]string{"--allowedTools"}, rules...)
}

// allowsEveryCommand reports whether a rule is like "Bash" or "Bash(*)". "Bash(* *)"
// counts too: it only leaves out commands without a space.
func allowsEveryCommand(rule string) bool {
	tool, pattern, _ := strings.Cut(rule, "(")
	return slices.Contains([]string{"Bash", "Monitor", "PowerShell"}, tool) && strings.Trim(pattern, ":*) ") == ""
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
			ToolName  string `json:"tool_name"`
			Unchecked string `json:"auto_mode_unchecked"` // why auto mode could not check it
		} `json:"permission_denials"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return "", errors.New("claude did not print a JSON result")
	}
	if v.SessionID != "" {
		run.SessionID = v.SessionID
	}
	run.NumTurns, run.CostUSD = v.NumTurns, v.TotalCostUSD
	unchecked := false
	for _, d := range v.PermissionDenials {
		unchecked = unchecked || d.Unchecked != ""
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
		if unchecked { // the result is then an ordinary answer, not the reason
			return "", fmt.Errorf("auto mode could not check some actions, so they were denied (stderr may say why); claude answered: %s", msg)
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

// splitTools splits a list at commas and spaces, as Claude Code does, but not inside
// parentheses.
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
		case (r == ',' || r == ' ') && depth == 0:
			add(i)
			start = i + 1
		}
	}
	add(len(s))
	return out
}

// parseDenyTools reads a list of deny rules. Claude Code silently ignores a rule
// that it cannot read, which would leave the job without that protection.
func parseDenyTools(s string) ([]string, error) {
	rules := splitTools(s)
	if s != "" && len(rules) == 0 {
		return nil, errors.New("the list names no tools")
	}
	for _, rule := range rules {
		if !isRule(rule) {
			return nil, fmt.Errorf("%q is not a rule such as Edit or \"Bash(git push *)\"", rule)
		}
	}
	return rules, nil
}

// isRule reports whether s is a tool name, or one followed by a pattern in
// parentheses that close at the very end. It refuses a flag, which a forgotten
// value turns into the list.
func isRule(s string) bool {
	tool, pattern, hasPattern := strings.Cut(s, "(")
	if tool == "" || tool[0] == '-' || strings.ContainsFunc(tool, unicode.IsSpace) || strings.Contains(tool, ")") {
		return false
	}
	if !hasPattern {
		return true
	}
	if isMCP(tool) && strings.Trim(pattern, "*)") != "" && strings.Index(pattern, ":") < 1 {
		// MCP tools have no main argument to match, only named ones.
		return false
	}
	depth, open := 1, true
	for i, r := range pattern {
		switch r {
		case '(':
			depth++
			open = true
		case ')':
			depth--
			open = false
		case ',', ' ':
			// Claude Code does not count parentheses: after the first closing one,
			// it splits the rule here into parts that match nothing.
			if !open {
				return false
			}
		}
		if depth == 0 {
			return i == len(pattern)-1
		}
	}
	return false
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
