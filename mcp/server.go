// Package mcp implements a newline-delimited JSON-RPC MCP server over a
// stdio-style stream. All protocol output goes to out; nothing else may
// write there. Requests are dispatched serially in read order.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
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
func Serve(ctx context.Context, in io.Reader, out io.Writer, tools []map[string]any, call Handler) error {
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
	s := &server{encoder: json.NewEncoder(out), tools: tools, call: call}
	reader := bufio.NewReaderSize(in, 64<<10)
	for {
		line, oversized, readErr := readLine(reader)
		if readErr != nil && readErr != io.EOF {
			if ctx.Err() != nil {
				return ctx.Err()
			}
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
		// Notifications get no response. Calls are serial, so a
		// notifications/cancelled can never arrive while a call is in flight.
		return nil
	}
	if !validID(req.ID) {
		return s.writeError(json.RawMessage("null"), -32600, "Invalid Request ID")
	}
	result, rpcErr := s.handle(ctx, req)
	response := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	if rpcErr != nil {
		response["error"] = rpcErr
	} else {
		response["result"] = result
	}
	return s.write(response)
}

func validID(raw json.RawMessage) bool {
	var id any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&id) != nil {
		return false
	}
	switch id.(type) {
	case string, json.Number:
		return true
	default:
		return false
	}
}

func (s *server) writeError(id json.RawMessage, code int, message string) error {
	return s.write(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
}

func (s *server) write(response map[string]any) error {
	return s.encoder.Encode(response)
}

func (s *server) handle(ctx context.Context, req request) (any, map[string]any) {
	if err := ctx.Err(); err != nil {
		return nil, map[string]any{"code": -32000, "message": err.Error()}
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
		if err != nil && ctx.Err() != nil {
			return nil, map[string]any{"code": -32800, "message": "Request cancelled"}
		}
		if err != nil {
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

func toolError(err error) map[string]any {
	if failure, ok := err.(interface{ OutcomeData() any }); ok {
		return map[string]any{"isError": true, "structuredContent": failure.OutcomeData(), "content": []any{map[string]any{"type": "text", "text": err.Error()}}}
	}
	return map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": err.Error()}}}
}
