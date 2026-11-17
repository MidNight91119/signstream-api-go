package ratelimit

import (
	"testing"
	"time"
)

func TestFixedWindowPerKey(t *testing.T) {
	now := time.Unix(0, 0)
	l := New(2, time.Hour, func() time.Time { return now })
	if !l.Hit("a") || !l.Hit("a") || l.Hit("a") {
		t.Fatal("limit of 2 not enforced")
	}
	if !l.Hit("b") || l.Remaining("b") != 1 {
		t.Fatal("keys are not independent")
	}
	now = now.Add(time.Hour)
	if !l.Hit("a") || l.Remaining("a") != 1 {
		t.Fatal("window did not reset")
	}
}
