package main

import "testing"

func TestRemoveJSON(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	if out := h.must("rm", "j", "--json"); out != "{\n  \"removed\": \"j\"\n}\n" {
		t.Errorf("got %s", out)
	}
}
