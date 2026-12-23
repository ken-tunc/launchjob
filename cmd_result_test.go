package main

import (
	"encoding/json"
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
