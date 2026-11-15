package engine

import "testing"

func TestPhaseLifecycle(t *testing.T) {
	e := &Engine{}
	if got := e.Phase("abc"); got != "" {
		t.Errorf("fresh engine returned phase %q, want empty", got)
	}
	e.SetPhase("abc", "pulling image")
	if got := e.Phase("abc"); got != "pulling image" {
		t.Errorf("Phase = %q, want %q", got, "pulling image")
	}
	// ids are independent
	e.SetPhase("def", "serving")
	if got := e.Phase("abc"); got != "pulling image" {
		t.Errorf("unrelated id clobbered: %q", got)
	}
	e.SetPhase("abc", "serving") // stage progression overwrites
	if got := e.Phase("abc"); got != "serving" {
		t.Errorf("Phase after overwrite = %q, want serving", got)
	}
	e.ClearPhase("abc")
	if got := e.Phase("abc"); got != "" {
		t.Errorf("Phase after clear = %q, want empty", got)
	}
	if got := e.Phase("def"); got != "serving" {
		t.Errorf("clear removed the wrong entry: %q", got)
	}
}
