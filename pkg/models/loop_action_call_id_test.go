package models

import "testing"

func TestLoopActionCallIDIsTheSameForTheSameToolCallOfAStep(t *testing.T) {
	a := LoopActionCallID("run-1", 3, "call_a")
	if a != LoopActionCallID("run-1", 3, "call_a") {
		t.Fatal("the same tool call of the same step got two ids")
	}
	for _, other := range []string{
		LoopActionCallID("run-2", 3, "call_a"),
		LoopActionCallID("run-1", 4, "call_a"),
		LoopActionCallID("run-1", 3, "call_b"),
	} {
		if other == a {
			t.Fatalf("a different run, step or call shares id %s", a)
		}
	}
}
