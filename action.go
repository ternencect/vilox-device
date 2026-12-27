package device

import (
	"context"
	"errors"
	"github.com/vilox-io/vilox-device/contracts"
	"github.com/vilox-io/vilox-device/providers"
	uiselect "github.com/vilox-io/vilox-device/selector"
)

type Point struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type ActRequest struct {
	ExpectedApp    string
	DurationMs     *int64
	Action         string
	Direction      string
	Selector       any
	X, Y           *float64
	Text           string
	Replace        bool
	Key            string
	To             *Point
	Sensitive      bool
	TargetIdentity any
}

// ActResult is the manual native input settlement at the Engine boundary.
// Facts are derived only from the verified executor reply or the transport's
// written-bytes evidence; none of them are inferred from error strings.
type ActResult struct {
	Selector  any                            `json:"selector,omitempty"`
	Facts     map[string]any                 `json:"facts"`
	Execution contracts.NativeExecutionReply `json:"execution"`
}

type ActOutcomeError struct {
	code      string
	cause     error
	facts     map[string]any
	execution contracts.NativeExecutionReply
}

func (e ActOutcomeError) Error() string {
	if e.cause != nil && e.code == "" {
		return e.cause.Error()
	}
	return e.code
}

func (e ActOutcomeError) Unwrap() error { return e.cause }

func (e ActOutcomeError) OutcomeData() any {
	data := make(map[string]any, len(e.facts)+1)
	for key, value := range e.facts {
		data[key] = value
	}
	if e.execution.RequestID != "" {
		data["execution"] = e.execution
	}
	return data
}

func inputFactMap(outcome, status string, partial bool, effect, code string, written bool) map[string]any {
	return map[string]any{
		"outcome": outcome,
		"status":  status,
		"partial": partial,
		"effect":  effect,
		"code":    code,
		"written": written,
	}
}

func nativeActFacts(reply contracts.NativeExecutionReply) map[string]any {
	effect := ""
	if reply.Act != nil {
		effect = reply.Act.Effect
	}
	outcome := "unknown"
	switch {
	case effect == "applied" && !reply.Partial:
		outcome = "applied"
	case effect == "not_applied" && !reply.Partial && reply.Status != "completed":
		outcome = "rejected_before_effect"
	case effect == "" && reply.Status == "rejected" && !reply.Partial:
		outcome = "rejected_before_effect"
	}
	return inputFactMap(outcome, reply.Status, reply.Partial, effect, reply.Code, true)
}

func nativeTransportActFacts(err error) map[string]any {
	written := false
	var transport *providers.TransportError
	if errors.As(err, &transport) {
		written = transport.Written
	} else {
		var protocol *providers.ProtocolError
		if errors.As(err, &protocol) {
			written = true
		}
	}
	if written {
		return inputFactMap("unknown", "", false, "unknown", "", true)
	}
	if transport == nil {
		return inputFactMap("unknown", "", false, "", "", false)
	}
	return inputFactMap("rejected_before_effect", "", false, "not_applied", "", false)
}

func actReplyError(reply contracts.NativeExecutionReply) error {
	code := reply.Code
	if code == "" {
		code = "DEVICE_ACTION_FAILED"
	}
	return ActOutcomeError{code: code, facts: nativeActFacts(reply), execution: reply}
}

func actTransportError(err error) error {
	return ActOutcomeError{cause: err, facts: nativeTransportActFacts(err)}
}

// TransportUnwritten requires evidence that no input was sent. A protocol
// failure already has a response, and an unclassified error proves nothing.
func TransportUnwritten(err error) bool {
	var transport *providers.TransportError
	if errors.As(err, &transport) {
		return !transport.Written
	}
	return errors.Is(err, providers.ErrNativeBindingUnavailable)
}

// RecoveredInputError reports a recovered runner death with the one fact the
// recovery itself proves: the input never executed. The generic transport
// facts cannot say this for binding-level failures (they stay unknown out of
// caution), but recovery only fires where execution never began.
func RecoveredInputError(err error) error {
	return ActOutcomeError{
		cause: err,
		facts: inputFactMap("rejected_before_effect", "", false, "", "", false),
	}
}

// ExecuteAction applies a single foreground action. A host can supply runner
// failure detection and a recovery hook. Unknown inputs are never replayed.
func ExecuteAction(ctx context.Context, provider providers.Provider, device contracts.Device, request ActRequest,
	nextSequence func() (string, error), recoverFailure func(error) bool, recoverRunner func(error) error) (ActResult, error) {
	if request.DurationMs != nil {
		ms := *request.DurationMs
		if request.Action != "longPress" || ms < 1 || device.Platform == "harmony" && ms < 1500 {
			return ActResult{}, errors.New("DEVICE_LONG_PRESS_DURATION_INVALID")
		}
	}
	app, err := provider.AppContext(ctx, device)
	if device.Platform == "ios" {
		if scoped, ok := provider.(interface {
			FollowForegroundAppContext(context.Context, contracts.Device) (string, error)
		}); ok {
			app, err = scoped.FollowForegroundAppContext(ctx, device)
		}
	}
	if err != nil {
		if recoverFailure != nil && recoverFailure(err) {
			return ActResult{}, RecoveredInputError(recoverRunner(err))
		}
		return ActResult{}, err
	}
	if request.ExpectedApp != "" && request.ExpectedApp != app {
		return ActResult{}, errors.New("AGENT_APP_CHANGED")
	}
	params := map[string]any{"app": app, "timeoutMs": int64(30000)}
	if device.Platform == "ios" && request.ExpectedApp == "" && request.TargetIdentity == nil {
		params["followForeground"] = true
	}
	if request.Action == "type" && request.Sensitive && request.TargetIdentity != nil {
		params["targetIdentity"] = request.TargetIdentity
	}
	target := map[string]any{}
	var canonicalSelector any
	if request.Selector != nil {
		selector, err := uiselect.Canonicalize(request.Selector)
		if err != nil {
			return ActResult{}, err
		}
		canonicalSelector = selector
		target["selector"] = selector
	} else if request.X != nil && request.Y != nil {
		target["point"] = []float64{*request.X, *request.Y}
	}
	action := map[string]any{}
	switch request.Action {
	case "tap":
		action["kind"] = "tap"
	case "longPress":
		action["kind"] = "longPress"
		duration := int64(1500)
		if request.DurationMs != nil {
			duration = *request.DurationMs
		}
		action["durationMs"] = duration
	case "type":
		action["kind"] = "type"
		action["text"] = request.Text
		action["mode"] = "append"
		if request.Replace {
			action["mode"] = "replace"
		}
	case "key":
		action["kind"] = "key"
		action["key"] = request.Key
	case "back":
		action["kind"] = "key"
		action["key"] = "Back"
	case "home":
		action["kind"] = "key"
		action["key"] = "Home"
	case "scroll":
		if canonicalSelector == nil {
			return ActResult{}, errors.New("SCROLL_CONTAINER_REQUIRED")
		}
		switch request.Direction {
		case "up", "down", "left", "right":
			action["kind"] = "swipe"
			action["direction"] = request.Direction
		default:
			return ActResult{}, errors.New("SCROLL_DIRECTION_INVALID")
		}
	case "swipe":
		action["kind"] = "swipe"
		action["direction"] = "up"
		if request.To != nil {
			action["kind"] = "drag"
			// A drag is directed by its endpoints, not a cardinal direction, and
			// the native contract rejects direction on drags outright.
			delete(action, "direction")
			action["durationMs"] = int64(800)
			action["to"] = map[string]any{"point": []float64{request.To.X, request.To.Y}}
		}
	default:
		return ActResult{}, errors.New("DEVICE_ACTION_UNSUPPORTED")
	}
	if len(target) != 0 {
		params["target"] = target
	}
	params["action"] = action
	sequence, err := nextSequence()
	if err != nil {
		if recoverFailure != nil && recoverFailure(err) {
			return ActResult{}, RecoveredInputError(recoverRunner(err))
		}
		return ActResult{}, err
	}
	command := contracts.NativeCommand{
		ProtocolVersion: contracts.NativeProtocolVersion,
		RequestID:       "act-" + sequence,
		SessionID:       device.SessionID,
		Sequence:        sequence,
		Operation:       "act",
		Params:          params,
		TimeoutMs:       30000,
	}
	reply, err := provider.Execute(ctx, device, command)
	if err != nil {
		if recoverFailure != nil && TransportUnwritten(err) && recoverFailure(err) {
			return ActResult{}, RecoveredInputError(recoverRunner(err))
		}
		return ActResult{}, actTransportError(err)
	}
	result := ActResult{Selector: canonicalSelector, Facts: nativeActFacts(reply), Execution: reply}
	if reply.Status != "completed" || reply.Partial || reply.Code != "" || result.Facts["outcome"] != "applied" {
		return result, actReplyError(reply)
	}
	return result, nil
}
