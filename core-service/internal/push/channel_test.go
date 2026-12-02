package push

import "testing"

func TestPushChannel(t *testing.T) {
	if androidChannel != "jobs" {
		t.Fatalf("androidChannel = %q, want jobs", androidChannel)
	}
}
