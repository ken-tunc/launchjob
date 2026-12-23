package main

import "testing"

func TestListWithoutJobs(t *testing.T) {
	h := newHarness(t)
	if out := h.must("list"); out != "no jobs\n" {
		t.Errorf("got %q", out)
	}
	if out := h.must("list", "--json"); out != "[]\n" {
		t.Errorf("--json: got %q, want an empty list", out)
	}
}
