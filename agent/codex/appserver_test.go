package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/chenhg5/cc-connect/core"
)

func TestNormalizeMode_DefaultPlanAliases(t *testing.T) {
	cases := map[string]string{
		"":         "default",
		"suggest":  "default",
		"default":  "default",
		"plan":     "plan",
		"edit":     "auto-edit",
		"auto":     "full-auto",
		"bypass":   "yolo",
		"unknown!": "default",
	}

	for in, want := range cases {
		if got := normalizeMode(in); got != want {
			t.Fatalf("normalizeMode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAgentPermissionModes_ExposeDefaultAndPlan(t *testing.T) {
	agent := &Agent{}
	modes := agent.PermissionModes()

	var haveDefault, havePlan, haveSuggest bool
	for _, mode := range modes {
		switch mode.Key {
		case "default":
			haveDefault = true
		case "plan":
			havePlan = true
		case "suggest":
			haveSuggest = true
		}
	}

	if !haveDefault {
		t.Fatal("PermissionModes() missing default")
	}
	if !havePlan {
		t.Fatal("PermissionModes() missing plan")
	}
	if haveSuggest {
		t.Fatal("PermissionModes() should not expose legacy suggest key")
	}
}

func TestAgentPermissionModes_DisplaySuggestForDefaultKey(t *testing.T) {
	agent := &Agent{}
	modes := agent.PermissionModes()

	for _, mode := range modes {
		if mode.Key != "default" {
			continue
		}
		if mode.Name != "Suggest" {
			t.Fatalf("default mode display name = %q, want Suggest", mode.Name)
		}
		if mode.NameZh != "建议" {
			t.Fatalf("default mode zh display name = %q, want 建议", mode.NameZh)
		}
		return
	}

	t.Fatal("PermissionModes() missing default")
}

func TestAppServerSessionSetLiveMode(t *testing.T) {
	s := &appServerSession{mode: "default"}
	s.alive.Store(true)

	if !s.SetLiveMode("plan") {
		t.Fatal("SetLiveMode(plan) = false, want true")
	}
	if got := s.mode; got != "plan" {
		t.Fatalf("mode = %q, want plan", got)
	}
	if s.SetLiveMode("yolo") {
		t.Fatal("SetLiveMode(yolo) = true, want false")
	}
	if got := s.mode; got != "plan" {
		t.Fatalf("mode after invalid switch = %q, want plan", got)
	}
}

func TestBuildAppServerUserInputResponse_MapsIndicesToQuestionIDs(t *testing.T) {
	params := map[string]any{
		"questions": []any{
			map[string]any{"id": "q1", "question": "First"},
			map[string]any{"id": "q2", "question": "Second"},
		},
	}
	updated := map[string]any{
		"answers": map[string]any{
			"0": "alpha",
			"1": map[string]any{"answers": []any{"beta"}},
		},
	}

	got := buildAppServerUserInputResponse(params, updated)
	answers, ok := got["answers"].(map[string]any)
	if !ok {
		t.Fatalf("answers = %#v, want map", got["answers"])
	}

	first := answers["q1"].(map[string]any)
	second := answers["q2"].(map[string]any)
	if first["answers"].([]string)[0] != "alpha" {
		t.Fatalf("q1 answers = %#v, want alpha", first["answers"])
	}
	if second["answers"].([]string)[0] != "beta" {
		t.Fatalf("q2 answers = %#v, want beta", second["answers"])
	}
}

func TestBuildAppServerInitializeParams_EnablesExperimentalAPI(t *testing.T) {
	params := buildAppServerInitializeParams()

	clientInfo, ok := params["clientInfo"].(map[string]any)
	if !ok {
		t.Fatalf("clientInfo = %#v, want map", params["clientInfo"])
	}
	if clientInfo["name"] != "cc-connect" {
		t.Fatalf("clientInfo.name = %#v, want cc-connect", clientInfo["name"])
	}

	caps, ok := params["capabilities"].(map[string]any)
	if !ok {
		t.Fatalf("capabilities = %#v, want map", params["capabilities"])
	}
	if caps["experimentalApi"] != true {
		t.Fatalf("capabilities.experimentalApi = %#v, want true", caps["experimentalApi"])
	}
}

func TestAppServerTransport_JSONLineRoundTrip(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()

	tr := newAppServerTransport(clientConn, clientConn, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go tr.readLoop(ctx)

	go func() {
		msg := readFramedJSONMessage(t, serverConn)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
		}
		if err := json.Unmarshal(msg, &req); err != nil {
			t.Errorf("unmarshal request: %v", err)
			return
		}
		if req.Method != "ping" {
			t.Errorf("method = %q, want ping", req.Method)
			return
		}

		writeFramedJSONMessage(t, serverConn, map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(req.ID),
			"result": map[string]any{
				"ok": true,
			},
		})
	}()

	result, err := tr.call(ctx, "ping", map[string]any{"value": 1})
	if err != nil {
		t.Fatalf("call: %v", err)
	}

	var payload struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(result, &payload); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if !payload.OK {
		t.Fatal("result ok = false, want true")
	}
}

func TestAppServerTransport_WriteMessage_UsesSingleJSONLine(t *testing.T) {
	var out bytes.Buffer
	tr := newAppServerTransport(strings.NewReader(""), &out, nil, nil)

	if err := tr.writeMessage(map[string]any{
		"jsonrpc": "2.0",
		"method":  "initialized",
	}); err != nil {
		t.Fatalf("writeMessage: %v", err)
	}

	got := out.String()
	if !strings.HasSuffix(got, "\n") {
		t.Fatalf("writeMessage output = %q, want trailing newline", got)
	}
	if strings.Contains(got, "Content-Length:") {
		t.Fatalf("writeMessage output = %q, should not contain Content-Length framing", got)
	}

	line := strings.TrimSuffix(got, "\n")
	var payload map[string]any
	if err := json.Unmarshal([]byte(line), &payload); err != nil {
		t.Fatalf("unmarshal line: %v", err)
	}
	if payload["method"] != "initialized" {
		t.Fatalf("method = %#v, want initialized", payload["method"])
	}
}

func TestAppServerSession_RequestUserInputResponse(t *testing.T) {
	var out bytes.Buffer
	s := &appServerSession{
		events:          make(chan core.Event, 1),
		ctx:             context.Background(),
		tr:              newAppServerTransport(bytes.NewReader(nil), &out, nil, nil),
		pendingRequests: make(map[string]appServerPendingRequest),
	}
	s.alive.Store(true)

	params := json.RawMessage(`{
		"questions": [
			{
				"id": "mode",
				"header": "Mode",
				"question": "Choose mode",
				"isOther": false,
				"isSecret": false,
				"options": [{"label":"Plan","description":"Read only"}]
			}
		]
	}`)

	s.handleServerRequest("item/tool/requestUserInput", json.RawMessage(`1`), params)

	evt := <-s.events
	if evt.ToolName != "AskUserQuestion" {
		t.Fatalf("tool name = %q, want AskUserQuestion", evt.ToolName)
	}
	if len(evt.Questions) != 1 || evt.Questions[0].Question != "Choose mode" {
		t.Fatalf("questions = %#v, want single parsed question", evt.Questions)
	}

	if err := s.RespondPermission("1", core.PermissionResult{
		Behavior: "allow",
		UpdatedInput: map[string]any{
			"answers": map[string]any{
				"0": "Plan",
			},
		},
	}); err != nil {
		t.Fatalf("RespondPermission: %v", err)
	}

	msg := readFramedJSONBytes(t, out.Bytes())
	var resp struct {
		Result struct {
			Answers map[string]struct {
				Answers []string `json:"answers"`
			} `json:"answers"`
		} `json:"result"`
	}
	if err := json.Unmarshal(msg, &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if got := resp.Result.Answers["mode"].Answers[0]; got != "Plan" {
		t.Fatalf("answer = %q, want Plan", got)
	}
}

func readFramedJSONBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	reader := bytes.NewReader(data)
	return readFramedJSONMessage(t, reader)
}

func readFramedJSONMessage(t *testing.T, r io.Reader) []byte {
	t.Helper()
	tr := newAppServerTransport(r, io.Discard, nil, nil)
	msg, err := tr.readMessage()
	if err != nil {
		t.Fatalf("readMessage: %v", err)
	}
	return msg
}

func writeFramedJSONMessage(t *testing.T, w io.Writer, v any) {
	t.Helper()
	tr := newAppServerTransport(bytes.NewReader(nil), w, nil, nil)
	if err := tr.writeMessage(v); err != nil {
		t.Fatalf("writeMessage: %v", err)
	}
}
