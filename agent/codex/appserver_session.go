package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chenhg5/cc-connect/core"
)

type appServerPendingRequest struct {
	RPCID  json.RawMessage
	Method string
	Params map[string]any
}

type appServerSession struct {
	workDir  string
	model    string
	effort   string
	mode     string
	extraEnv []string

	events chan core.Event

	ctx    context.Context
	cancel context.CancelFunc

	cmd *exec.Cmd
	tr  *appServerTransport

	mu                   sync.Mutex
	sendMu               sync.Mutex
	wg                   sync.WaitGroup
	closeOnce            sync.Once
	threadID             string
	resolvedModel        string
	pendingRequests      map[string]appServerPendingRequest
	planTextByTurn       map[string]string
	planDeliveredByTurn  map[string]bool
	streamedAgentItems   map[string]bool
	streamedReasoningIDs map[string]bool

	alive atomic.Bool
}

func newAppServerSession(ctx context.Context, workDir, model, effort, mode, resumeID string, extraEnv []string) (*appServerSession, error) {
	sessionCtx, cancel := context.WithCancel(ctx)

	s := &appServerSession{
		workDir:              workDir,
		model:                model,
		effort:               effort,
		mode:                 normalizeMode(mode),
		extraEnv:             extraEnv,
		events:               make(chan core.Event, 64),
		ctx:                  sessionCtx,
		cancel:               cancel,
		pendingRequests:      make(map[string]appServerPendingRequest),
		planTextByTurn:       make(map[string]string),
		planDeliveredByTurn:  make(map[string]bool),
		streamedAgentItems:   make(map[string]bool),
		streamedReasoningIDs: make(map[string]bool),
	}
	s.alive.Store(true)

	cmd := exec.CommandContext(sessionCtx, "codex", "app-server", "--listen", "stdio://", "--session-source", "cli")
	cmd.Dir = workDir
	if len(extraEnv) > 0 {
		cmd.Env = core.MergeEnv(os.Environ(), extraEnv)
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("codex app-server: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("codex app-server: stdout pipe: %w", err)
	}

	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("codex app-server: start: %w", err)
	}

	s.cmd = cmd
	s.tr = newAppServerTransport(stdout, stdin, s.handleNotification, s.handleServerRequest)

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.tr.readLoop(s.ctx)
	}()

	s.wg.Add(1)
	go s.waitLoop(&stderrBuf)

	if err := s.initializeClient(); err != nil {
		_ = s.Close()
		return nil, err
	}
	if err := s.attachThread(resumeID); err != nil {
		_ = s.Close()
		return nil, err
	}

	return s, nil
}

func (s *appServerSession) waitLoop(stderrBuf *bytes.Buffer) {
	defer s.wg.Done()

	err := s.cmd.Wait()
	if err != nil && s.ctx.Err() == nil {
		msg := strings.TrimSpace(stderrBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		s.emit(core.Event{Type: core.EventError, Error: fmt.Errorf("%s", msg)})
	}

	if tid := s.CurrentSessionID(); tid != "" {
		patchSessionSource(tid)
	}
}

func buildAppServerInitializeParams() map[string]any {
	return map[string]any{
		"clientInfo": map[string]any{
			"name":    "cc-connect",
			"version": "dev",
		},
		"capabilities": map[string]any{
			"experimentalApi": true,
		},
	}
}

func (s *appServerSession) initializeClient() error {
	if _, err := s.tr.call(s.ctx, "initialize", buildAppServerInitializeParams()); err != nil {
		return fmt.Errorf("codex app-server: initialize: %w", err)
	}
	if err := s.tr.notify("initialized", nil); err != nil {
		return fmt.Errorf("codex app-server: initialized: %w", err)
	}
	return nil
}

func (s *appServerSession) attachThread(resumeID string) error {
	var resp struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
		Model string `json:"model"`
	}

	if resumeID != "" && resumeID != core.ContinueSession {
		params := map[string]any{
			"threadId":               resumeID,
			"persistExtendedHistory": true,
		}
		if s.workDir != "" {
			params["cwd"] = s.workDir
		}
		if s.model != "" {
			params["model"] = s.model
		}
		result, err := s.tr.call(s.ctx, "thread/resume", params)
		if err != nil {
			return fmt.Errorf("codex app-server: thread/resume: %w", err)
		}
		if err := json.Unmarshal(result, &resp); err != nil {
			return fmt.Errorf("codex app-server: decode thread/resume: %w", err)
		}
	} else {
		params := map[string]any{
			"experimentalRawEvents":  false,
			"persistExtendedHistory": true,
		}
		if s.workDir != "" {
			params["cwd"] = s.workDir
		}
		if s.model != "" {
			params["model"] = s.model
		}
		result, err := s.tr.call(s.ctx, "thread/start", params)
		if err != nil {
			return fmt.Errorf("codex app-server: thread/start: %w", err)
		}
		if err := json.Unmarshal(result, &resp); err != nil {
			return fmt.Errorf("codex app-server: decode thread/start: %w", err)
		}
	}

	if resp.Thread.ID == "" {
		return fmt.Errorf("codex app-server: empty thread id")
	}

	s.mu.Lock()
	s.threadID = resp.Thread.ID
	if resp.Model != "" {
		s.resolvedModel = resp.Model
	}
	s.mu.Unlock()
	return nil
}

func (s *appServerSession) Send(prompt string, images []core.ImageAttachment, files []core.FileAttachment) error {
	if !s.alive.Load() {
		return fmt.Errorf("session is closed")
	}

	s.sendMu.Lock()
	defer s.sendMu.Unlock()

	if len(files) > 0 {
		filePaths := core.SaveFilesToDisk(s.workDir, files)
		prompt = core.AppendFileRefs(prompt, filePaths)
	}

	prompt, imagePaths, err := s.stageImages(prompt, images)
	if err != nil {
		return err
	}

	collabMode, err := s.buildCollaborationMode()
	if err != nil {
		return err
	}
	threadID := s.CurrentSessionID()
	if threadID == "" {
		return fmt.Errorf("codex app-server: missing thread id")
	}

	params := map[string]any{
		"threadId":          threadID,
		"input":             buildAppServerUserInputs(prompt, imagePaths),
		"collaborationMode": collabMode,
	}
	if s.workDir != "" {
		params["cwd"] = s.workDir
	}

	if _, err := s.tr.call(s.ctx, "turn/start", params); err != nil {
		s.emit(core.Event{Type: core.EventError, Error: err})
		return fmt.Errorf("codex app-server: turn/start: %w", err)
	}
	return nil
}

func buildAppServerUserInputs(prompt string, imagePaths []string) []map[string]any {
	inputs := make([]map[string]any, 0, 1+len(imagePaths))
	if strings.TrimSpace(prompt) != "" {
		inputs = append(inputs, map[string]any{
			"type":          "text",
			"text":          prompt,
			"text_elements": []any{},
		})
	}
	for _, path := range imagePaths {
		inputs = append(inputs, map[string]any{
			"type": "localImage",
			"path": path,
		})
	}
	if len(inputs) == 0 {
		inputs = append(inputs, map[string]any{
			"type":          "text",
			"text":          "",
			"text_elements": []any{},
		})
	}
	return inputs
}

func (s *appServerSession) stageImages(prompt string, images []core.ImageAttachment) (string, []string, error) {
	if len(images) == 0 {
		return prompt, nil, nil
	}

	imgDir := filepath.Join(s.workDir, ".cc-connect", "images")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		return "", nil, fmt.Errorf("codex app-server: create image dir: %w", err)
	}

	imagePaths := make([]string, 0, len(images))
	for i, img := range images {
		ext := codexImageExt(img.MimeType)
		fname := fmt.Sprintf("img_%d_%d%s", time.Now().UnixMilli(), i, ext)
		fpath := filepath.Join(imgDir, fname)
		if err := os.WriteFile(fpath, img.Data, 0o644); err != nil {
			return "", nil, fmt.Errorf("codex app-server: save image: %w", err)
		}
		imagePaths = append(imagePaths, fpath)
	}

	if strings.TrimSpace(prompt) == "" {
		prompt = "Please analyze the attached image(s)."
	}
	return prompt, imagePaths, nil
}

func (s *appServerSession) buildCollaborationMode() (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	mode := normalizeMode(s.mode)
	if !isAppServerMode(mode) {
		return nil, fmt.Errorf("codex app-server: unsupported live mode %q", mode)
	}

	model := s.model
	if model == "" {
		model = s.resolvedModel
	}
	if model == "" {
		return nil, fmt.Errorf("codex app-server: no model available for collaboration mode")
	}

	settings := map[string]any{
		"model":                  model,
		"reasoning_effort":       nil,
		"developer_instructions": nil,
	}
	if s.effort != "" {
		settings["reasoning_effort"] = s.effort
	}
	return map[string]any{
		"mode":     mode,
		"settings": settings,
	}, nil
}

func (s *appServerSession) handleNotification(method string, params json.RawMessage) {
	payload := jsonRawMap(params)

	switch method {
	case "thread/started":
		thread := jsonMap(payload["thread"])
		if tid := getMapString(thread, "id"); tid != "" {
			s.mu.Lock()
			s.threadID = tid
			s.mu.Unlock()
		}

	case "item/agentMessage/delta":
		itemID := getMapString(payload, "itemId")
		if itemID != "" {
			s.mu.Lock()
			s.streamedAgentItems[itemID] = true
			s.mu.Unlock()
		}
		if delta := getMapString(payload, "delta"); delta != "" {
			s.emit(core.Event{Type: core.EventText, Content: delta})
		}

	case "item/reasoning/textDelta":
		itemID := getMapString(payload, "itemId")
		if itemID != "" {
			s.mu.Lock()
			s.streamedReasoningIDs[itemID] = true
			s.mu.Unlock()
		}
		if delta := getMapString(payload, "delta"); delta != "" {
			s.emit(core.Event{Type: core.EventThinking, Content: delta})
		}

	case "turn/plan/updated":
		s.handleTurnPlanUpdated(payload)

	case "item/started":
		s.handleItemStarted(payload)

	case "item/completed":
		s.handleItemCompleted(payload)

	case "turn/completed":
		s.handleTurnCompleted(payload)

	case "error":
		if msg := getMapString(payload, "message"); msg != "" {
			s.emit(core.Event{Type: core.EventError, Error: fmt.Errorf("%s", msg)})
		}
	}
}

func (s *appServerSession) handleTurnPlanUpdated(payload map[string]any) {
	turnID := getMapString(payload, "turnId")
	if turnID == "" {
		return
	}
	text := buildAppServerPlanText(getMapString(payload, "explanation"), getMapSlice(payload, "plan"))
	if text == "" {
		return
	}
	s.mu.Lock()
	s.planTextByTurn[turnID] = text
	s.mu.Unlock()
}

func (s *appServerSession) handleItemStarted(payload map[string]any) {
	item := jsonMap(payload["item"])
	if len(item) == 0 {
		return
	}

	switch getMapString(item, "type") {
	case "commandExecution":
		command := getMapString(item, "command")
		if command != "" {
			s.emit(core.Event{Type: core.EventToolUse, ToolName: "Bash", ToolInput: command})
		}
	case "mcpToolCall":
		server := getMapString(item, "server")
		tool := getMapString(item, "tool")
		args := formatJSON(item["arguments"])
		s.emit(core.Event{Type: core.EventToolUse, ToolName: "MCP", ToolInput: strings.TrimSpace(server + "/" + tool + "\n" + args)})
	case "dynamicToolCall":
		s.emit(core.Event{Type: core.EventToolUse, ToolName: getMapString(item, "tool"), ToolInput: formatJSON(item["arguments"])})
	case "webSearch":
		if query := getMapString(item, "query"); query != "" {
			s.emit(core.Event{Type: core.EventToolUse, ToolName: "WebSearch", ToolInput: query})
		}
	case "imageView":
		if path := getMapString(item, "path"); path != "" {
			s.emit(core.Event{Type: core.EventToolUse, ToolName: "ImageView", ToolInput: path})
		}
	}
}

func (s *appServerSession) handleItemCompleted(payload map[string]any) {
	item := jsonMap(payload["item"])
	if len(item) == 0 {
		return
	}

	itemType := getMapString(item, "type")
	itemID := getMapString(item, "id")
	turnID := getMapString(payload, "turnId")

	switch itemType {
	case "agentMessage":
		text := getMapString(item, "text")
		s.mu.Lock()
		streamed := s.streamedAgentItems[itemID]
		delete(s.streamedAgentItems, itemID)
		s.mu.Unlock()
		if text != "" && !streamed {
			s.emit(core.Event{Type: core.EventText, Content: text})
		}

	case "reasoning":
		text := joinStrings(getMapSlice(item, "content"))
		if text == "" {
			text = joinStrings(getMapSlice(item, "summary"))
		}
		s.mu.Lock()
		streamed := s.streamedReasoningIDs[itemID]
		delete(s.streamedReasoningIDs, itemID)
		s.mu.Unlock()
		if text != "" && !streamed {
			s.emit(core.Event{Type: core.EventThinking, Content: text})
		}

	case "plan":
		if text := getMapString(item, "text"); text != "" {
			s.mu.Lock()
			s.planDeliveredByTurn[turnID] = true
			delete(s.planTextByTurn, turnID)
			s.mu.Unlock()
			s.emit(core.Event{Type: core.EventText, Content: text})
		}

	case "commandExecution":
		output := getMapString(item, "aggregatedOutput")
		if output == "" {
			exitCode := getFloat(item, "exitCode")
			if exitCode >= 0 {
				output = fmt.Sprintf("exit code: %d", int(exitCode))
			}
		}
		if output != "" {
			s.emit(core.Event{Type: core.EventToolResult, ToolResult: output})
		}

	case "fileChange":
		changes := getMapSlice(item, "changes")
		if len(changes) > 0 {
			s.emit(core.Event{Type: core.EventToolResult, ToolResult: summarizeFileChanges(changes)})
		}

	case "mcpToolCall":
		if result := formatJSON(item["result"]); result != "" && result != "null" {
			s.emit(core.Event{Type: core.EventToolResult, ToolResult: result})
		}

	case "dynamicToolCall":
		if content := formatJSON(item["contentItems"]); content != "" && content != "null" {
			s.emit(core.Event{Type: core.EventToolResult, ToolResult: content})
		}
	}
}

func summarizeFileChanges(changes []any) string {
	paths := make([]string, 0, len(changes))
	for _, raw := range changes {
		change := jsonMap(raw)
		path := getMapString(change, "destinationPath")
		if path == "" {
			path = getMapString(change, "sourcePath")
		}
		if path != "" {
			paths = append(paths, path)
		}
	}
	if len(paths) == 0 {
		return fmt.Sprintf("applied %d file change(s)", len(changes))
	}
	return strings.Join(paths, "\n")
}

func (s *appServerSession) handleTurnCompleted(payload map[string]any) {
	turn := jsonMap(payload["turn"])
	turnID := getMapString(turn, "id")
	status := getMapString(turn, "status")

	if status == "failed" {
		errMsg := getMapString(jsonMap(turn["error"]), "message")
		if errMsg == "" {
			errMsg = "turn failed"
		}
		s.cleanupTurnState(turnID)
		s.emit(core.Event{Type: core.EventError, Error: fmt.Errorf("%s", errMsg)})
		return
	}

	var planText string
	s.mu.Lock()
	if !s.planDeliveredByTurn[turnID] {
		planText = s.planTextByTurn[turnID]
	}
	s.cleanupTurnStateLocked(turnID)
	s.mu.Unlock()

	if planText != "" {
		s.emit(core.Event{Type: core.EventText, Content: planText})
	}
	s.emit(core.Event{Type: core.EventResult, SessionID: s.CurrentSessionID(), Done: true})
}

func (s *appServerSession) cleanupTurnState(turnID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cleanupTurnStateLocked(turnID)
}

func (s *appServerSession) cleanupTurnStateLocked(turnID string) {
	delete(s.planTextByTurn, turnID)
	delete(s.planDeliveredByTurn, turnID)
}

func (s *appServerSession) handleServerRequest(method string, id json.RawMessage, params json.RawMessage) {
	switch method {
	case "item/commandExecution/requestApproval",
		"item/fileChange/requestApproval",
		"item/permissions/requestApproval",
		"item/tool/requestUserInput",
		"execCommandApproval",
		"applyPatchApproval":
	default:
		_ = s.tr.respondError(id, -32601, "method not implemented")
		return
	}

	payload := jsonRawMap(params)
	if payload == nil {
		_ = s.tr.respondError(id, -32602, "invalid params")
		return
	}

	reqID := jsonIDKey(id)
	s.mu.Lock()
	s.pendingRequests[reqID] = appServerPendingRequest{
		RPCID:  id,
		Method: method,
		Params: payload,
	}
	s.mu.Unlock()

	toolName, toolInput := summarizeAppServerRequest(method, payload)
	evt := core.Event{
		Type:         core.EventPermissionRequest,
		RequestID:    reqID,
		ToolName:     toolName,
		ToolInput:    toolInput,
		ToolInputRaw: payload,
	}
	if method == "item/tool/requestUserInput" {
		evt.Questions = parseAppServerQuestions(payload)
	}
	s.emit(evt)
}

func summarizeAppServerRequest(method string, params map[string]any) (string, string) {
	switch method {
	case "item/commandExecution/requestApproval":
		command := getMapString(params, "command")
		if command == "" {
			command = formatJSON(params["commandActions"])
		}
		return "Bash", strings.TrimSpace(command)

	case "execCommandApproval":
		return "Bash", strings.Join(jsonStringSlice(params["command"]), " ")

	case "item/fileChange/requestApproval", "applyPatchApproval":
		reason := getMapString(params, "reason")
		grantRoot := getMapString(params, "grantRoot")
		if grantRoot == "" {
			grantRoot = getMapString(params, "grant_root")
		}
		switch {
		case reason != "" && grantRoot != "":
			return "ApplyPatch", reason + "\n" + grantRoot
		case reason != "":
			return "ApplyPatch", reason
		case grantRoot != "":
			return "ApplyPatch", grantRoot
		default:
			return "ApplyPatch", formatJSON(params)
		}

	case "item/permissions/requestApproval":
		reason := getMapString(params, "reason")
		perms := summarizePermissionProfile(jsonMap(params["permissions"]))
		return "RequestPermissions", strings.TrimSpace(reason + "\n" + perms)

	case "item/tool/requestUserInput":
		qs := parseAppServerQuestions(params)
		lines := make([]string, 0, len(qs))
		for _, q := range qs {
			lines = append(lines, q.Question)
		}
		return "AskUserQuestion", strings.Join(lines, "\n")
	}

	return "Permission", formatJSON(params)
}

func summarizePermissionProfile(perms map[string]any) string {
	if len(perms) == 0 {
		return ""
	}
	return formatJSON(perms)
}

func parseAppServerQuestions(params map[string]any) []core.UserQuestion {
	rawQuestions := getMapSlice(params, "questions")
	questions := make([]core.UserQuestion, 0, len(rawQuestions))
	for _, raw := range rawQuestions {
		qm := jsonMap(raw)
		if len(qm) == 0 {
			continue
		}

		q := core.UserQuestion{
			Question: getMapString(qm, "question"),
			Header:   getMapString(qm, "header"),
		}
		for _, rawOpt := range getMapSlice(qm, "options") {
			opt := jsonMap(rawOpt)
			q.Options = append(q.Options, core.UserQuestionOption{
				Label:       getMapString(opt, "label"),
				Description: getMapString(opt, "description"),
			})
		}
		questions = append(questions, q)
	}
	return questions
}

func (s *appServerSession) RespondPermission(requestID string, result core.PermissionResult) error {
	if !s.alive.Load() {
		return fmt.Errorf("session is closed")
	}

	s.mu.Lock()
	req, ok := s.pendingRequests[requestID]
	if ok {
		delete(s.pendingRequests, requestID)
	}
	s.mu.Unlock()

	if !ok {
		return fmt.Errorf("unknown permission request %q", requestID)
	}

	allow := strings.EqualFold(result.Behavior, "allow")
	var payload any

	switch req.Method {
	case "item/commandExecution/requestApproval":
		if allow {
			payload = map[string]any{"decision": "accept"}
		} else {
			payload = map[string]any{"decision": "decline"}
		}

	case "item/fileChange/requestApproval":
		if allow {
			payload = map[string]any{"decision": "accept"}
		} else {
			payload = map[string]any{"decision": "decline"}
		}

	case "item/permissions/requestApproval":
		payload = buildAppServerPermissionsResponse(req.Params, allow)

	case "item/tool/requestUserInput":
		payload = buildAppServerUserInputResponse(req.Params, result.UpdatedInput)

	case "execCommandApproval", "applyPatchApproval":
		if allow {
			payload = map[string]any{"decision": "approved"}
		} else {
			payload = map[string]any{"decision": "denied"}
		}

	default:
		return fmt.Errorf("unsupported permission request method %q", req.Method)
	}

	return s.tr.respondSuccess(req.RPCID, payload)
}

func buildAppServerPermissionsResponse(params map[string]any, allow bool) map[string]any {
	if !allow {
		return map[string]any{
			"permissions": map[string]any{},
			"scope":       "turn",
		}
	}
	return map[string]any{
		"permissions": jsonMap(params["permissions"]),
		"scope":       "turn",
	}
}

func buildAppServerUserInputResponse(params, updatedInput map[string]any) map[string]any {
	answersOut := make(map[string]any)
	rawQuestions := getMapSlice(params, "questions")
	updatedAnswers := jsonMap(updatedInput["answers"])

	for idx, raw := range rawQuestions {
		q := jsonMap(raw)
		if len(q) == 0 {
			continue
		}
		id := getMapString(q, "id")
		if id == "" {
			continue
		}
		answers := extractAppServerAnswer(updatedAnswers, id, idx)
		if len(answers) == 0 {
			continue
		}
		answersOut[id] = map[string]any{"answers": answers}
	}

	return map[string]any{"answers": answersOut}
}

func extractAppServerAnswer(updatedAnswers map[string]any, questionID string, idx int) []string {
	if direct := parseAnswerPayload(updatedAnswers[questionID]); len(direct) > 0 {
		return direct
	}
	if indexed := parseAnswerPayload(updatedAnswers[strconv.Itoa(idx)]); len(indexed) > 0 {
		return indexed
	}
	return nil
}

func parseAnswerPayload(raw any) []string {
	switch v := raw.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		return []string{v}
	case map[string]any:
		items := getMapSlice(v, "answers")
		out := make([]string, 0, len(items))
		for _, item := range items {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func buildAppServerPlanText(explanation string, plan []any) string {
	var sb strings.Builder
	if explanation != "" {
		sb.WriteString(explanation)
		if len(plan) > 0 {
			sb.WriteString("\n\n")
		}
	}

	for i, raw := range plan {
		step := jsonMap(raw)
		if len(step) == 0 {
			continue
		}
		status := strings.ReplaceAll(getMapString(step, "status"), "_", " ")
		text := getMapString(step, "step")
		if text == "" {
			continue
		}
		if status != "" {
			sb.WriteString(fmt.Sprintf("%d. [%s] %s\n", i+1, status, text))
		} else {
			sb.WriteString(fmt.Sprintf("%d. %s\n", i+1, text))
		}
	}

	return strings.TrimSpace(sb.String())
}

func joinStrings(items []any) string {
	parts := make([]string, 0, len(items))
	for _, raw := range items {
		if s, ok := raw.(string); ok && s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n")
}

func getMapString(m map[string]any, key string) string {
	if len(m) == 0 {
		return ""
	}
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func getMapSlice(m map[string]any, key string) []any {
	if len(m) == 0 {
		return nil
	}
	if v, ok := m[key].([]any); ok {
		return v
	}
	return nil
}

func getFloat(m map[string]any, key string) float64 {
	if len(m) == 0 {
		return -1
	}
	if v, ok := m[key].(float64); ok {
		return v
	}
	return -1
}

func jsonRawMap(raw json.RawMessage) map[string]any {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		slog.Debug("codex app-server: failed to decode json object", "error", err)
		return nil
	}
	return out
}

func jsonMap(raw any) map[string]any {
	if raw == nil {
		return nil
	}
	if m, ok := raw.(map[string]any); ok {
		return m
	}
	return nil
}

func jsonStringSlice(raw any) []string {
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func formatJSON(v any) string {
	if v == nil {
		return ""
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

func (s *appServerSession) emit(ev core.Event) {
	if ev.SessionID == "" {
		ev.SessionID = s.CurrentSessionID()
	}
	select {
	case s.events <- ev:
	case <-s.ctx.Done():
	}
}

func (s *appServerSession) SetLiveMode(mode string) bool {
	mode = normalizeMode(mode)
	if !isAppServerMode(mode) || !s.alive.Load() {
		return false
	}
	s.mu.Lock()
	s.mode = mode
	s.mu.Unlock()
	return true
}

func (s *appServerSession) Events() <-chan core.Event {
	return s.events
}

func (s *appServerSession) CurrentSessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.threadID
}

func (s *appServerSession) Alive() bool {
	return s.alive.Load()
}

func (s *appServerSession) Close() error {
	s.alive.Store(false)
	s.cancel()

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		s.closeOnce.Do(func() {
			close(s.events)
		})
		return nil
	case <-time.After(8 * time.Second):
		if s.cmd != nil && s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
		}
		go func() {
			<-done
			s.closeOnce.Do(func() {
				close(s.events)
			})
		}()
		return nil
	}
}
