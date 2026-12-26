package device

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/vilox-io/vilox-device/contracts"
	"github.com/vilox-io/vilox-device/providers"
)

// ManageApp runs one platform application-management action and returns the
// application identity it applied to. An install that arrives without an
// AppID resolves it from the artifact first; every action keeps the
// provider's request validation and the caller's context deadline.
func ManageApp(ctx context.Context, provider providers.Provider, target contracts.Device, req providers.AppRequest) (string, error) {
	manager, ok := provider.(providers.AppManager)
	if !ok {
		return "", errors.New("APP_MANAGEMENT_UNSUPPORTED")
	}
	if req.Action == "install" && req.AppID == "" {
		appID, err := manager.AppArtifactIdentity(ctx, target, req.Artifact)
		if err != nil {
			return "", err
		}
		req.AppID = appID
	}
	if err := manager.ExecuteApp(ctx, target, req, appCommands{}); err != nil {
		return "", err
	}
	return req.AppID, nil
}

type appCommands struct{}

func (appCommands) Run(ctx context.Context, command providers.Command) ([]byte, error) {
	return providers.Run(ctx, command)
}

func (appCommands) RunFile(ctx context.Context, command providers.Command, path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	command.Stdin = data
	return providers.Run(ctx, command)
}

// LaunchNative uses the prepared executor for launches that must also bind
// the runner's active application context.
func LaunchNative(ctx context.Context, provider providers.Provider, target contracts.Device, nativeOperation, sequence string, params map[string]any) (contracts.NativeExecutionReply, error) {
	// The execution registry reads its transport deadline from the
	// context, not from the command's TimeoutMs: the runner's budget
	// starts on receipt while the Engine's covers the whole round trip.
	// An API caller's request context carries no deadline, so without
	// this bound the dispatch fails closed before any byte is written.
	execCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return provider.Execute(execCtx, target, contracts.NativeCommand{
		ProtocolVersion: contracts.NativeProtocolVersion,
		RequestID:       "app-launch-" + sequence,
		SessionID:       target.SessionID,
		Sequence:        sequence,
		Operation:       nativeOperation,
		Params:          params,
		TimeoutMs:       int64((15 * time.Second).Milliseconds()),
	})
}

func LaunchResult(reply contracts.NativeExecutionReply) error {
	if reply.Status != "completed" {
		code := reply.Code
		if code == "" {
			code = "NATIVE_LIFECYCLE_FAILED"
		}
		return errors.New(code)
	}
	return nil
}

// NativeLaunch selects the same launch path for the CLI, host and standalone
// sessions. An iOS runner tracks the active app used for future UI reads.
func NativeLaunch(target contracts.Device, request providers.AppRequest) (string, map[string]any) {
	if request.Action != "launch" {
		return "", nil
	}
	params := map[string]any{"app": request.AppID}
	if len(request.Arguments) > 0 {
		params["arguments"] = request.Arguments
	}
	if request.Ability != "" {
		params["abilityName"] = request.Ability
	}
	if len(params) > 1 {
		return "launch", params
	}
	if target.Platform == "ios" && target.SessionID != "" {
		return "activate", params
	}
	return "", nil
}
