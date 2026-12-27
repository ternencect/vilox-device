// Package mcp implements a newline-delimited JSON-RPC MCP server over a
// stdio-style stream. All protocol output goes to out; nothing else may
// write there. Tool calls are dispatched serially in read order.
package mcp

import (
	"bufio"
	"bytes"
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
)

// Handler runs a single tool call. name is the MCP tool name and args is the
// client-supplied arguments object, which may be empty but is never nil.
type Handler func(context.Context, string, map[string]any) (any, error)

const maxLineBytes = 2 << 20

// protocolVersions lists MCP protocol versions this server accepts, newest
// first. The server echoes the client's version when it is in this list,
// otherwise it answers with the newest supported version.
var protocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

const serverName = "vilox-device"

var Version = "dev"

// Serve runs the MCP loop until in reaches EOF, the stream fails, or ctx is
// done. tools is returned verbatim from tools/list; call handles tools/call.
// If in is an io.Closer it is closed when ctx is done so a blocked read ends.
func Serve(parent context.Context, in io.Reader, out io.Writer, tools []map[string]any, call Handler) (err error) {
	ctx, cancel := context.WithCancel(parent)
	s := &server{encoder: json.NewEncoder(out), tools: tools, call: call, cancel: cancel, pending: make(map[string]*list.Element)}
	readStopped := make(chan struct{})
	stopRead := context.AfterFunc(ctx, func() {
		defer close(readStopped)
		if closer, ok := in.(io.Closer); ok {
			_ = closer.Close()
		}
	})
	defer func() {
		if !stopRead() {
			<-readStopped
		}
	}()
	// The host closes its sessions as soon as Serve returns. Stop the
	// active call and drain queued cancellations before handing them back.
	defer func() {
		cancel()
		s.worker.Wait()
		if s.writeErr != nil {
			err = s.writeErr
		} else if parent.Err() != nil {
			err = parent.Err()
		}
	}()
	reader := bufio.NewReaderSize(in, 64<<10)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, oversized, readErr := readLine(reader)
		if readErr != nil && readErr != io.EOF {
			return readErr
		}
		if len(line) == 0 && !oversized && readErr == io.EOF {
			return nil
		}
		if err := s.serveOne(ctx, line, oversized); err != nil {
			return err
		}
		if readErr == io.EOF {
			return nil
		}
	}
}

type server struct {
	encoder *json.Encoder
	tools   []map[string]any
	call    Handler
	cancel  context.CancelFunc

	outputMu sync.Mutex
	writeErr error

	mu      sync.Mutex
	queue   list.List
	pending map[string]*list.Element
	running bool
	worker  sync.WaitGroup
}

type toolCall struct {
	request request
	key     string
	cancel  context.CancelFunc
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  map[string]any  `json:"params"`
}

func readLine(reader *bufio.Reader) (line []byte, oversized bool, err error) {
	for {
		fragment, readErr := reader.ReadSlice('\n')
		if len(fragment) > 0 && fragment[len(fragment)-1] == '\n' {
			fragment = fragment[:len(fragment)-1]
		}
		if !oversized {
			if len(line)+len(fragment) > maxLineBytes {
				oversized = true
				line = nil
			} else {
				line = append(line, fragment...)
			}
		}
		if readErr == bufio.ErrBufferFull {
			continue
		}
		return line, oversized, readErr
	}
}

func (s *server) serveOne(ctx context.Context, line []byte, oversized bool) error {
	if oversized {
		return s.writeError(json.RawMessage("null"), -32700, "Parse error: request exceeds 2 MB")
	}
	if len(bytes.TrimSpace(line)) == 0 {
		return nil
	}
	if !json.Valid(line) {
		return s.writeError(json.RawMessage("null"), -32700, "Parse error")
	}
	var req request
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.UseNumber()
	if decoder.Decode(&req) != nil || req.JSONRPC != "2.0" || req.Method == "" {
		return s.writeError(json.RawMessage("null"), -32600, "Invalid Request")
	}
	if len(req.ID) == 0 {
		if req.Method == "notifications/cancelled" {
			raw, _ := json.Marshal(req.Params["requestId"])
			return s.cancelCall(requestID(raw))
		}
		return nil
	}
	key := requestID(req.ID)
	if key == "" {
		return s.writeError(json.RawMessage("null"), -32600, "Invalid Request ID")
	}
	s.mu.Lock()
	if s.pending[key] != nil {
		s.mu.Unlock()
		return s.writeError(req.ID, -32600, "Request ID is already in flight")
	}
	if req.Method != "tools/call" {
		s.mu.Unlock()
		result, rpcErr := s.handle(ctx, req)
		return s.respond(req, result, rpcErr)
	}
	s.pending[key] = s.queue.PushBack(&toolCall{request: req, key: key})
	if !s.running {
		s.running = true
		s.worker.Add(1)
		go s.runCalls(ctx)
	}
	s.mu.Unlock()
	return nil
}

// Only this worker invokes the host. The reader stays available for
// notifications, including cancellation of a call still waiting in the FIFO.
func (s *server) runCalls(ctx context.Context) {
	defer s.worker.Done()
	s.mu.Lock()
	for s.queue.Len() > 0 {
		front := s.queue.Front()
		call := front.Value.(*toolCall)
		requestCtx, cancel := context.WithCancel(ctx)
		call.cancel = cancel
		s.mu.Unlock()

		result, rpcErr := s.handle(requestCtx, call.request)
		cancel()

		s.mu.Lock()
		delete(s.pending, call.key)
		s.queue.Remove(front)
		s.mu.Unlock()
		_ = s.respond(call.request, result, rpcErr)
		s.mu.Lock()
	}
	s.running = false
	s.mu.Unlock()
}

func (s *server) cancelCall(key string) error {
	s.mu.Lock()
	element := s.pending[key]
	if element == nil {
		s.mu.Unlock()
		return nil
	}
	call := element.Value.(*toolCall)
	if call.cancel != nil {
		call.cancel()
		s.mu.Unlock()
		return nil
	}
	s.queue.Remove(element)
	delete(s.pending, key)
	s.mu.Unlock()
	return s.writeError(call.request.ID, -32800, "Request cancelled")
}

func (s *server) respond(req request, result any, rpcErr map[string]any) error {
	response := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	if rpcErr != nil {
		response["error"] = rpcErr
	} else {
		response["result"] = result
	}
	return s.write(response)
}

func requestID(raw json.RawMessage) string {
	var id any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&id) != nil {
		return ""
	}
	switch value := id.(type) {
	case string:
		return "string:" + value
	case json.Number:
		return "number:" + value.String()
	default:
		return ""
	}
}

func (s *server) writeError(id json.RawMessage, code int, message string) error {
	return s.write(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
}

func (s *server) write(response map[string]any) error {
	s.outputMu.Lock()
	defer s.outputMu.Unlock()
	if s.writeErr == nil {
		s.writeErr = s.encoder.Encode(response)
		if s.writeErr != nil {
			s.cancel()
		}
	}
	return s.writeErr
}

func (s *server) handle(ctx context.Context, req request) (any, map[string]any) {
	if err := ctx.Err(); err != nil {
		return nil, map[string]any{"code": -32800, "message": "Request cancelled"}
	}
	switch req.Method {
	case "initialize":
		return map[string]any{
			"protocolVersion": negotiate(req.Params["protocolVersion"]),
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": serverName, "version": Version},
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": s.tools}, nil
	case "tools/call":
		name, _ := req.Params["name"].(string)
		if name == "" {
			return nil, map[string]any{"code": -32602, "message": "Missing tool name"}
		}
		args, ok := req.Params["arguments"].(map[string]any)
		if !ok {
			if _, present := req.Params["arguments"]; present {
				return nil, map[string]any{"code": -32602, "message": "arguments must be an object"}
			}
			args = map[string]any{}
		}
		value, err := s.call(ctx, name, args)
		if err != nil {
			if ctx.Err() != nil {
				cancelled := map[string]any{"code": -32800, "message": "Request cancelled"}
				if data := outcomeData(err); data != nil {
					cancelled["data"] = data
				}
				return nil, cancelled
			}
			return toolError(err), nil
		}
		result, marshalErr := toolResult(value)
		if marshalErr != nil {
			return toolError(marshalErr), nil
		}
		return result, nil
	default:
		return nil, map[string]any{"code": -32601, "message": "Method not found"}
	}
}

func negotiate(requested any) string {
	if version, ok := requested.(string); ok {
		for _, supported := range protocolVersions {
			if version == supported {
				return version
			}
		}
	}
	return protocolVersions[0]
}

// ImageResult returns PNG pixels separately from the structured UI tree.
type ImageResult struct {
	Metadata map[string]any
	PNG      []byte
}

func toolResult(value any) (map[string]any, error) {
	if frame, ok := value.(ImageResult); ok {
		raw, err := json.Marshal(frame.Metadata)
		if err != nil {
			return nil, err
		}
		return map[string]any{"content": []any{
			map[string]any{"type": "text", "text": string(raw)},
			map[string]any{"type": "image", "data": frame.PNG, "mimeType": "image/png"},
		}, "structuredContent": frame.Metadata}, nil
	}
	raw, ok := value.(json.RawMessage)
	if !ok {
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		raw = encoded
	}
	result := map[string]any{"content": []any{map[string]any{"type": "text", "text": string(raw)}}}
	if len(raw) > 0 && raw[0] == '{' && json.Valid(raw) {
		result["structuredContent"] = raw
	}
	return result, nil
}

func outcomeData(err error) any {
	var failure interface{ OutcomeData() any }
	if errors.As(err, &failure) {
		return failure.OutcomeData()
	}
	return nil
}

func toolError(err error) map[string]any {
	if data := outcomeData(err); data != nil {
		return map[string]any{"isError": true, "structuredContent": data, "content": []any{map[string]any{"type": "text", "text": err.Error()}}}
	}
	return map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": err.Error()}}}
}
