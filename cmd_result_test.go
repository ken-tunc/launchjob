package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestResultExplainsWhyThereIsNone(t *testing.T) {
	h := newHarness(t)
	fakeClaude(t, "true")
	h.must("add", "a", "--every", "1h", "--claude", "hi")
	h.fails("has not run yet", "result", "a")

	h.saveRun("a", &Run{ID: "20261224T090000.000Z", Status: statusTimedOut, Error: "too slow"}, nil)
	h.fails("has no result: timed_out (too slow)", "result", "a")

	id, lock, err := h.app.store.createRun("a")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	h.saveRun("a", &Run{ID: id, Status: statusRunning, StartedAt: time.Now()}, nil)
	h.fails("still running", "result", "a", "--run", id)
}

func TestResultPrintsTheAnswer(t *testing.T) {
	h := newHarness(t)
	fakeClaude(t, "true")
	h.must("add", "a", "--every", "1h", "--claude", "hi")
	const older, newer = "20261224T090000.000Z", "20261224T100000.000Z"
	h.saveRun("a", &Run{ID: older, Status: statusSucceeded, Claude: &ClaudeRun{SessionID: "s-1"}}, map[string]string{"result.md": "first <&>"})
	h.saveRun("a", &Run{ID: newer, Status: statusSucceeded}, map[string]string{"result.md": "second"})

	if out := h.must("result", "a"); out != "second" { // no session to continue
		t.Errorf("latest: %q", out)
	}
	if out := h.must("result", "a", "--run", older); !strings.HasPrefix(out, "first <&>\n(") || !strings.HasSuffix(out, "claude --resume s-1)\n") {
		t.Errorf("--run: %q", out)
	}
	var got struct{ ID, Result string }
	if err := json.Unmarshal([]byte(h.must("result", "a", "--run", older, "--json")), &got); err != nil || got.ID != older || got.Result != "first <&>" {
		t.Errorf("--json: %+v, %v", got, err)
	}
}

func TestResultQuotesTheDirectory(t *testing.T) {
	h := newHarness(t)
	fakeClaude(t, `echo '{"subtype":"success","result":"hi"}'`)
	dir := filepath.Join(t.TempDir(), "it's my $HOME")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	h.must("add", "agent", "--every", "1h", "--cwd", dir, "--claude", "look")
	h.must("run", "agent")
	_, hint, _ := strings.Cut(h.must("result", "agent"), "continue with: ")
	cd, _, _ := strings.Cut(hint, " && ")
	out, err := exec.Command("/bin/sh", "-c", cd+" && pwd").Output()
	if err != nil || strings.TrimSpace(string(out)) != dir {
		t.Errorf("%s: went to %q, %v", cd, out, err)
	}
}
