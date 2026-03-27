package core

import (
	"testing"
	"time"
)

func TestMessageDedup_DefaultWindow(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	d := NewMessageDedup(0)
	d.now = func() time.Time { return base }

	if got := d.Window(); got != DefaultDedupWindow {
		t.Fatalf("Window() = %v, want %v", got, DefaultDedupWindow)
	}
	if d.IsDuplicate("msg-1") {
		t.Fatal("first sighting should not be duplicate")
	}
	if !d.IsDuplicate("msg-1") {
		t.Fatal("second sighting within default window should be duplicate")
	}

	base = base.Add(DefaultDedupWindow + time.Second)
	if d.IsDuplicate("msg-1") {
		t.Fatal("message should expire after the default dedup window")
	}
}

func TestMessageDedup_CustomWindow(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	d := NewMessageDedup(5 * time.Minute)
	d.now = func() time.Time { return base }

	if got := d.Window(); got != 5*time.Minute {
		t.Fatalf("Window() = %v, want %v", got, 5*time.Minute)
	}
	if d.IsDuplicate("msg-2") {
		t.Fatal("first sighting should not be duplicate")
	}

	base = base.Add(3 * time.Minute)
	if !d.IsDuplicate("msg-2") {
		t.Fatal("message should still be duplicate within custom window")
	}

	base = base.Add(3 * time.Minute)
	if d.IsDuplicate("msg-2") {
		t.Fatal("message should expire after custom dedup window")
	}
}
