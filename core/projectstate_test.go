package core

import (
	"path/filepath"
	"testing"
)

func TestProjectState_SaveLoadAndClear(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "projects", "demo.state.json")

	store := NewProjectStateStore(statePath)
	store.SetWorkDirOverride("/tmp/demo")
	store.Save()

	reloaded := NewProjectStateStore(statePath)
	if got := reloaded.WorkDirOverride(); got != "/tmp/demo" {
		t.Fatalf("WorkDirOverride() = %q, want %q", got, "/tmp/demo")
	}

	reloaded.ClearWorkDirOverride()
	reloaded.Save()

	cleared := NewProjectStateStore(statePath)
	if got := cleared.WorkDirOverride(); got != "" {
		t.Fatalf("WorkDirOverride() after clear = %q, want empty", got)
	}
}

func TestProjectState_PlanReturnModeBySessionKey(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "projects", "demo.state.json")

	store := NewProjectStateStore(statePath)
	store.SetPlanReturnMode("feishu:chat1:user1", "yolo")
	store.Save()

	reloaded := NewProjectStateStore(statePath)
	if got := reloaded.PlanReturnMode("feishu:chat1:user1"); got != "yolo" {
		t.Fatalf("PlanReturnMode() = %q, want %q", got, "yolo")
	}

	reloaded.ClearPlanReturnMode("feishu:chat1:user1")
	reloaded.Save()

	cleared := NewProjectStateStore(statePath)
	if got := cleared.PlanReturnMode("feishu:chat1:user1"); got != "" {
		t.Fatalf("PlanReturnMode() after clear = %q, want empty", got)
	}
}
