package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
)

type appServerRPCOutcome struct {
	result json.RawMessage
	err    *appServerRPCError
}

type appServerRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *appServerRPCError) Error() string {
	if e == nil {
		return "json-rpc error"
	}
	return fmt.Sprintf("json-rpc %d: %s", e.Code, e.Message)
}

type appServerNotifyHandler func(method string, params json.RawMessage)
type appServerRequestHandler func(method string, id json.RawMessage, params json.RawMessage)

// appServerTransport implements newline-delimited JSON-RPC 2.0 over stdio.
type appServerTransport struct {
	in  *bufio.Reader
	out io.Writer

	mu sync.Mutex

	nextID atomic.Int64

	pendingMu sync.Mutex
	pending   map[string]chan appServerRPCOutcome

	onNotif appServerNotifyHandler
	onReq   appServerRequestHandler
}

func newAppServerTransport(in io.Reader, out io.Writer, onNotif appServerNotifyHandler, onReq appServerRequestHandler) *appServerTransport {
	return &appServerTransport{
		in:      bufio.NewReader(in),
		out:     out,
		pending: make(map[string]chan appServerRPCOutcome),
		onNotif: onNotif,
		onReq:   onReq,
	}
}

func (t *appServerTransport) readLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		msg, err := t.readMessage()
		if err != nil {
			if err != io.EOF && ctx.Err() == nil {
				slog.Debug("codex app-server: read error", "error", err)
			}
			t.cancelAll(fmt.Errorf("codex app-server transport closed: %w", err))
			return
		}
		if len(bytes.TrimSpace(msg)) == 0 {
			continue
		}
		t.dispatchMessage(msg)
	}
}

func (t *appServerTransport) readMessage() ([]byte, error) {
	for {
		line, err := t.in.ReadBytes('\n')
		if err != nil {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				return trimmed, nil
			}
			return nil, err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		return trimmed, nil
	}
}

func (t *appServerTransport) dispatchMessage(msg []byte) {
	var env struct {
		JSONRPC string             `json:"jsonrpc"`
		ID      json.RawMessage    `json:"id"`
		Method  string             `json:"method"`
		Params  json.RawMessage    `json:"params"`
		Result  json.RawMessage    `json:"result"`
		Error   *appServerRPCError `json:"error"`
	}
	if err := json.Unmarshal(msg, &env); err != nil {
		slog.Debug("codex app-server: skipping non-json message", "error", err)
		return
	}

	if env.Method != "" {
		if isJSONRPCIDNullOrAbsent(env.ID) {
			if t.onNotif != nil {
				t.onNotif(env.Method, env.Params)
			}
			return
		}
		if t.onReq != nil {
			t.onReq(env.Method, env.ID, env.Params)
		}
		return
	}

	if !isJSONRPCIDNullOrAbsent(env.ID) {
		t.completePending(env.ID, env.Result, env.Error)
	}
}

func isJSONRPCIDNullOrAbsent(id json.RawMessage) bool {
	if len(id) == 0 {
		return true
	}
	return bytes.Equal(bytes.TrimSpace(id), []byte("null"))
}

func jsonIDKey(id json.RawMessage) string {
	id = bytes.TrimSpace(id)
	var n json.Number
	if json.Unmarshal(id, &n) == nil {
		return string(n)
	}
	var s string
	if json.Unmarshal(id, &s) == nil {
		return s
	}
	return string(id)
}

func (t *appServerTransport) completePending(id json.RawMessage, result json.RawMessage, rpcErr *appServerRPCError) {
	key := jsonIDKey(id)
	t.pendingMu.Lock()
	ch, ok := t.pending[key]
	delete(t.pending, key)
	t.pendingMu.Unlock()
	if !ok {
		slog.Debug("codex app-server: unmatched rpc response", "id", key)
		return
	}
	select {
	case ch <- appServerRPCOutcome{result: result, err: rpcErr}:
	default:
	}
}

func (t *appServerTransport) cancelAll(err error) {
	t.pendingMu.Lock()
	defer t.pendingMu.Unlock()
	for key, ch := range t.pending {
		select {
		case ch <- appServerRPCOutcome{err: &appServerRPCError{Code: -32000, Message: err.Error()}}:
		default:
		}
		delete(t.pending, key)
	}
}

func (t *appServerTransport) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := t.nextID.Add(1)
	key := strconv.FormatInt(id, 10)
	ch := make(chan appServerRPCOutcome, 1)

	t.pendingMu.Lock()
	t.pending[key] = ch
	t.pendingMu.Unlock()

	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		req["params"] = params
	}

	if err := t.writeMessage(req); err != nil {
		t.pendingMu.Lock()
		delete(t.pending, key)
		t.pendingMu.Unlock()
		return nil, err
	}

	select {
	case <-ctx.Done():
		t.pendingMu.Lock()
		delete(t.pending, key)
		t.pendingMu.Unlock()
		return nil, ctx.Err()
	case out := <-ch:
		if out.err != nil {
			return nil, out.err
		}
		return out.result, nil
	}
}

func (t *appServerTransport) notify(method string, params any) error {
	msg := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
	}
	if params != nil {
		msg["params"] = params
	}
	return t.writeMessage(msg)
}

func (t *appServerTransport) respondSuccess(id json.RawMessage, result any) error {
	msg := map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(bytes.TrimSpace(id)),
		"result":  result,
	}
	return t.writeMessage(msg)
}

func (t *appServerTransport) respondError(id json.RawMessage, code int, message string) error {
	msg := map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(bytes.TrimSpace(id)),
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	}
	return t.writeMessage(msg)
}

func (t *appServerTransport) writeMessage(v any) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	body, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal json-rpc message: %w", err)
	}
	if _, err := t.out.Write(body); err != nil {
		return fmt.Errorf("write body: %w", err)
	}
	if _, err := t.out.Write([]byte{'\n'}); err != nil {
		return fmt.Errorf("write newline: %w", err)
	}
	return nil
}
