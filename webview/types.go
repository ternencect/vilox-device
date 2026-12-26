// Package webview owns the App debug protocol layer that platform adapters
// produce: the browser/page interfaces, the CDP and WebKit Inspector wire
// implementations and the Linux process/socket inventory helpers those
// adapters share. It holds no device leases, Engine scopes, evidence or
// per-owner lifecycle.
package webview

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/vilox-io/vilox-device/contracts"
)

type Target = contracts.WebTarget

// Inventory carries the targets for this exact read and its private attachment
// descriptors. An inventory is never retained across operations.
type Inventory struct {
	Targets []Target
	browser Browser
	attach  func(context.Context, string) (Page, error)
}

func (i Inventory) attachPage(ctx context.Context, browser Browser, id string) (Page, error) {
	if i.browser != browser || i.attach == nil {
		return nil, errors.New("WEBVIEW_TARGET_NOT_OWNED")
	}
	return i.attach(ctx, id)
}

// Page.Call sends at most once. Implementations return a DispatchError whose
// Sent bit is conservative at the actual wire-send boundary. There is no retry.
// The returned raw value is the protocol method's result (without its envelope).
type Page interface {
	Call(context.Context, string, map[string]any, bool) (json.RawMessage, error)
	FrameDocument(context.Context, string, string) (FrameDocument, error)
	Close() error
}

// A frame is reached through its retained owner node in an already App-owned
// page. Protocol frame/context identity selects its document, never its URL or
// a new debugger inventory entry. Page may route to an attached iframe session.
type FrameDocument struct {
	Page     Page
	ObjectID string
}

type Browser interface {
	Targets(context.Context) (Inventory, error)
	// Attach consumes this browser's inventory within the same synchronous
	// read/bind while the caller holds the browser owner mutex. Never persist or
	// reuse it across operations.
	Attach(context.Context, Inventory, string) (Page, error)
	Close() error
}

type Adapter interface {
	Open(context.Context, contracts.Device, string, Options) (Browser, error)
}

type Options struct{ DebugPort int }

// A complete platform inventory found no App-owned debugger yet. This is an
// empty discovery result, never a transport/permission/owner-validation error.
var ErrNoTargets = errors.New("WEBVIEW_NO_TARGETS")

type DispatchError struct {
	Sent  bool
	Code  string
	Cause error
}

func (e *DispatchError) Error() string { return e.Code }
func (e *DispatchError) Unwrap() error { return e.Cause }

func WasSent(err error) bool {
	var dispatched *DispatchError
	return errors.As(err, &dispatched) && dispatched.Sent
}
