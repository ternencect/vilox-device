package webview

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

const maxProtocolBytes = 8 << 20

func protocolDeadline(ctx context.Context) time.Time {
	deadline := time.Now().Add(8 * time.Second)
	if value, ok := ctx.Deadline(); ok && value.Before(deadline) {
		deadline = value
	}
	return deadline
}

// Cancellation stops admission and read-only work. A mutation already admitted
// at the single-send boundary keeps its reply drain under the original protocol
// deadline, so cancellation cannot discard an actual completion a moment later.
// Deadline/transport loss still returns Sent:true; no request is repeated.
func protocolCallContext(ctx context.Context, mutation bool) (context.Context, context.CancelFunc) {
	deadline := protocolDeadline(ctx)
	if mutation {
		ctx = context.WithoutCancel(ctx)
	}
	return context.WithDeadline(ctx, deadline)
}

type remoteResult struct {
	Result struct {
		ObjectID string          `json:"objectId"`
		Value    json.RawMessage `json:"value"`
	} `json:"result"`
	Exception json.RawMessage `json:"exceptionDetails"`
	WasThrown bool            `json:"wasThrown"`
}

// RemoteObject decodes a protocol evaluate/callFunctionOn reply into the remote
// object's identity. Exceptions and non-object results reject the document.
func RemoteObject(raw json.RawMessage) (string, error) {
	var result remoteResult
	if json.Unmarshal(raw, &result) != nil || len(result.Exception) > 0 || result.WasThrown || result.Result.ObjectID == "" {
		return "", errors.New("WEBVIEW_DOCUMENT_UNAVAILABLE")
	}
	return result.Result.ObjectID, nil
}

// RemoteValue decodes a protocol evaluate/callFunctionOn reply produced with
// returnByValue into out.
func RemoteValue(raw json.RawMessage, out any) error {
	var result remoteResult
	if json.Unmarshal(raw, &result) != nil || len(result.Exception) > 0 || result.WasThrown || len(result.Result.Value) == 0 {
		return errors.New("WEBVIEW_RESULT_UNAVAILABLE")
	}
	return json.Unmarshal(result.Result.Value, out)
}

// A frame bind must resolve the document the frame's committed navigation
// produced, never the initial about:blank document a pending navigation is
// about to replace: every later inspect/action compares that document's URL
// against the bind expectation. The URL check rides inside this single
// evaluation so a matching frame costs exactly one round trip. A mismatch
// yields null (no object), which the caller treats as a navigation still in
// flight and waits out within the protocol deadline.
func frameDocumentExpression(url string) string {
	encoded, err := json.Marshal(url)
	if err != nil {
		return "null"
	}
	return "document.location.href===" + string(encoded) + "?document:null"
}

// randomID replaces the former Engine store identifier source; debug protocol
// identities need only uniqueness within this process.
func randomID(prefix string) string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return prefix + "_" + hex.EncodeToString(b[:])
}
