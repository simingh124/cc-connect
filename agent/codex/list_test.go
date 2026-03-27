package codex

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGetSessionDetails_ParsesTranscriptMetadata(t *testing.T) {
	tmpDir := t.TempDir()
	codexHome := filepath.Join(tmpDir, ".codex")
	sessionsDir := filepath.Join(codexHome, "sessions", "2026", "03", "26")
	if err := os.MkdirAll(sessionsDir, 0o755); err != nil {
		t.Fatalf("mkdir sessions dir: %v", err)
	}

	sessionID := "019d288c-test"
	transcriptPath := filepath.Join(sessionsDir, "rollout-2026-03-26T05-09-25-"+sessionID+".jsonl")
	transcript := "" +
		`{"timestamp":"2026-03-26T05:09:25Z","type":"session_meta","payload":{"id":"019d288c-from-file","cwd":"/repo/from-meta","originator":"cc-connect","source":"cli"}}` + "\n" +
		`{"timestamp":"2026-03-26T05:09:26Z","type":"turn_context","payload":{"cwd":"/repo/from-turn","model":"gpt-5.4","effort":"high","approval_policy":"never","sandbox_policy":{"type":"danger-full-access"},"collaboration_mode":{"mode":"plan"}}}` + "\n" +
		`{"timestamp":"2026-03-26T05:09:27Z","type":"event_msg","payload":{"type":"task_started","model_context_window":243200}}` + "\n" +
		`{"timestamp":"2026-03-26T05:09:28Z","type":"event_msg","payload":{"type":"token_count","info":{"model_context_window":256000,"last_token_usage":{"total_tokens":12345}}}}` + "\n" +
		`{"timestamp":"2026-03-26T05:09:29Z","type":"response_item","payload":{"role":"assistant","content":[{"type":"output_text","text":"status [ctx: ~42%]"}]}}` + "\n"
	if err := os.WriteFile(transcriptPath, []byte(transcript), 0o644); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	t.Setenv("CODEX_HOME", codexHome)

	details, err := getSessionDetails(sessionID)
	if err != nil {
		t.Fatalf("getSessionDetails: %v", err)
	}
	if details == nil {
		t.Fatal("getSessionDetails returned nil details")
	}

	if details.SessionID != "019d288c-from-file" {
		t.Fatalf("SessionID = %q, want %q", details.SessionID, "019d288c-from-file")
	}
	if details.Originator != "cc-connect" {
		t.Fatalf("Originator = %q, want cc-connect", details.Originator)
	}
	if details.Source != "cli" {
		t.Fatalf("Source = %q, want cli", details.Source)
	}
	if details.Cwd != "/repo/from-turn" {
		t.Fatalf("Cwd = %q, want /repo/from-turn", details.Cwd)
	}
	if details.Model != "gpt-5.4" {
		t.Fatalf("Model = %q, want gpt-5.4", details.Model)
	}
	if details.ReasoningEffort != "high" {
		t.Fatalf("ReasoningEffort = %q, want high", details.ReasoningEffort)
	}
	if details.CollaborationMode != "plan" {
		t.Fatalf("CollaborationMode = %q, want plan", details.CollaborationMode)
	}
	if details.ApprovalPolicy != "never" {
		t.Fatalf("ApprovalPolicy = %q, want never", details.ApprovalPolicy)
	}
	if details.SandboxMode != "danger-full-access" {
		t.Fatalf("SandboxMode = %q, want danger-full-access", details.SandboxMode)
	}
	if !details.HasOfficialContext {
		t.Fatal("HasOfficialContext = false, want true")
	}
	if details.OfficialContextPct != 42 {
		t.Fatalf("OfficialContextPct = %d, want 42", details.OfficialContextPct)
	}
	if details.ModelContextWindow != 256000 {
		t.Fatalf("ModelContextWindow = %d, want 256000", details.ModelContextWindow)
	}
	if details.LastTurnTotalTokens != 12345 {
		t.Fatalf("LastTurnTotalTokens = %d, want 12345", details.LastTurnTotalTokens)
	}
}

func TestParseOfficialCtxPercent(t *testing.T) {
	tests := []struct {
		name string
		text string
		want int
		ok   bool
	}{
		{name: "present", text: "hello [ctx: ~17%]", want: 17, ok: true},
		{name: "missing", text: "hello", want: 0, ok: false},
		{name: "malformed", text: "hello [ctx: ~x%]", want: 0, ok: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseOfficialCtxPercent(tt.text)
			if ok != tt.ok {
				t.Fatalf("ok = %v, want %v", ok, tt.ok)
			}
			if got != tt.want {
				t.Fatalf("got = %d, want %d", got, tt.want)
			}
		})
	}
}
