package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	device "github.com/vilox-io/vilox-device"
	"github.com/vilox-io/vilox-device/contracts"
	"github.com/vilox-io/vilox-device/lock"
	"github.com/vilox-io/vilox-device/mcp"
	"github.com/vilox-io/vilox-device/providers"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	if len(os.Args) != 2 {
		return errors.New("usage: vilox-device version|doctor|mcp|update")
	}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	binary, err = filepath.EvalSymlinks(binary)
	if err != nil {
		return err
	}
	payload := filepath.Dir(filepath.Dir(binary))
	switch os.Args[1] {
	case "version":
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"version": mcp.Version, "protocol": contracts.NativeProtocolVersion})
	case "doctor":
		return doctor(payload)
	case "update":
		return update(ctx)
	case "mcp":
		host := &host{client: device.Client{Payload: payload}, sessions: make(map[string]*device.Session)}
		err := mcp.Serve(ctx, os.Stdin, os.Stdout, tools(), host.call)
		for _, session := range host.sessions {
			err = errors.Join(err, session.Close())
		}
		return err
	default:
		return errors.New("UNKNOWN_COMMAND")
	}
}

func doctor(payload string) error {
	report := map[string]any{"version": mcp.Version}
	for _, tool := range []string{"adb", "hdc", "xcrun", "xcodebuild", "java"} {
		path, err := providers.InstalledToolE(tool)
		if err == nil {
			_, err = exec.LookPath(path)
		}
		report[tool] = err == nil
	}
	for _, file := range []string{"native/vilox-device.apk", "native/harmony/entry-default-unsigned.hap", "native/harmony/entry-ohosTest-unsigned.hap", "native/ios-simulator/vilox-simulator.xctestrun", "native/ios-physical/vilox-physical.xctestrun", "templates/ios/brand-runner.py"} {
		info, err := os.Stat(filepath.Join(payload, file))
		report[file] = err == nil && info.Mode().IsRegular()
	}
	_, iosErr := providers.LoadIOSSigningConfig()
	_, harmonyErr := providers.LoadHarmonyExecutorSigningConfig()
	report["iosSigningConfigured"] = iosErr == nil
	report["harmonySigningConfigured"] = harmonyErr == nil
	return json.NewEncoder(os.Stdout).Encode(report)
}

type host struct {
	client   device.Client
	sessions map[string]*device.Session
}

type args struct {
	AbilityName string
	Arguments   map[string]string
	DeviceID    string
	Action      string
	AppID       string
	Path        string
	Projection  contracts.ObservationProjection
	Input       *device.ActRequest
}

func tools() []map[string]any {
	str := map[string]any{"type": "string"}
	choice := func(values ...string) any { return map[string]any{"type": "string", "enum": values} }
	number := map[string]any{"type": "number"}
	input := map[string]any{"type": "object", "required": []string{"action"}, "additionalProperties": false,
		"properties": map[string]any{
			"action":      choice("tap", "longPress", "type", "key", "back", "home", "scroll", "swipe"),
			"expectedApp": str, "selector": map[string]any{"type": "object"}, "direction": choice("up", "down", "left", "right"),
			"x": number, "y": number, "to": map[string]any{"type": "object", "required": []string{"x", "y"}, "properties": map[string]any{"x": number, "y": number}},
			"sensitive": map[string]any{"type": "boolean"}, "targetIdentity": map[string]any{"type": "object"},
			"text": str, "replace": map[string]any{"type": "boolean"}, "key": str,
		}}
	return []map[string]any{
		{"name": "vilox_device", "description": "List local devices. Prepare a deviceId before observe or act. For act, pass input with action and selector or x,y. Release when finished.", "inputSchema": map[string]any{
			"type": "object", "required": []string{"action"}, "additionalProperties": false, "properties": map[string]any{
				"action": choice("list", "prepare", "observe", "act", "release"), "deviceId": str, "projection": choice("tree", "pixels", "combined"), "input": input,
			}}},
		{"name": "vilox_app", "description": "Manage apps on a prepared device. Use an absolute path for install and appId for launch, stop or uninstall.", "inputSchema": map[string]any{
			"type": "object", "required": []string{"action", "deviceId"}, "additionalProperties": false, "properties": map[string]any{
				"action": choice("list", "install", "uninstall", "launch", "stop"), "deviceId": str, "appId": str, "path": str,
				"abilityName": str, "arguments": map[string]any{"type": "object", "additionalProperties": str},
			}}},
	}
}

func (h *host) call(ctx context.Context, name string, arguments map[string]any) (any, error) {
	if name != "vilox_device" && name != "vilox_app" {
		return nil, errors.New("UNKNOWN_TOOL")
	}
	raw, err := json.Marshal(arguments)
	if err != nil {
		return nil, err
	}
	var a args
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	decoder.UseNumber()
	if err := decoder.Decode(&a); err != nil {
		return nil, err
	}
	timeout := 30 * time.Second
	if name == "vilox_app" {
		timeout = time.Minute
	}
	if a.Action == "prepare" || a.Action == "install" {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if name == "vilox_device" && a.Action == "list" {
		devices, failures, err := h.client.List(ctx)
		if err != nil && len(failures) == 0 {
			return nil, err
		}
		return map[string]any{"devices": devices, "failures": failures}, nil
	}
	if a.DeviceID == "" {
		return nil, errors.New("DEVICE_ID_REQUIRED")
	}
	session := h.sessions[a.DeviceID]
	if name == "vilox_device" && a.Action == "prepare" {
		if session != nil {
			return nil, lock.ErrBusy
		}
		session, err := h.client.Open(ctx, a.DeviceID)
		if err != nil {
			return nil, err
		}
		h.sessions[a.DeviceID] = session
		return map[string]bool{"ready": true}, nil
	}
	if session == nil {
		return nil, errors.New("DEVICE_NOT_PREPARED")
	}
	if name == "vilox_app" {
		switch a.Action {
		case "list":
			return session.Apps(ctx)
		case "stop":
			a.Action = "terminate"
		case "launch", "uninstall":
		case "install":
			if !filepath.IsAbs(a.Path) {
				return nil, errors.New("ABSOLUTE_PATH_REQUIRED")
			}
		default:
			return nil, errors.New("UNKNOWN_APP_ACTION")
		}
		if a.Action != "install" && !providers.ValidAppID(a.AppID) {
			return nil, errors.New("APP_ID_INVALID")
		}
		if a.Action != "launch" && (a.AbilityName != "" || len(a.Arguments) > 0) {
			return nil, errors.New("LAUNCH_ARGUMENTS_UNEXPECTED")
		}
		id, err := session.App(ctx, providers.AppRequest{AppID: a.AppID, Artifact: a.Path, Action: a.Action, Ability: a.AbilityName, Arguments: a.Arguments})
		return map[string]string{"appId": id}, err
	}
	switch a.Action {
	case "release":
		delete(h.sessions, a.DeviceID)
		return map[string]bool{"released": true}, session.Close()
	case "observe":
		switch a.Projection {
		case "":
			a.Projection = contracts.ObserveCombined
		case contracts.ObserveCombined, contracts.ObserveTree, contracts.ObservePixels:
		default:
			return nil, errors.New("INVALID_PROJECTION")
		}
		obs, err := session.Observe(ctx, a.Projection)
		if err != nil {
			return nil, err
		}
		meta := map[string]any{"appId": obs.AppContext, "viewport": obs.Viewport, "captureSeq": obs.CaptureSeq}
		if contracts.ObservationHasTree(obs.Projection) {
			meta["tree"] = obs.Tree
			meta["treeComplete"] = obs.TreeComplete
		}
		if len(obs.Screenshot) > 0 {
			return mcp.ImageResult{PNG: obs.Screenshot, Metadata: meta}, nil
		}
		return meta, nil
	case "act":
		if a.Input == nil || (a.Input.X == nil) != (a.Input.Y == nil) || (a.Input.X != nil && a.Input.Selector != nil) {
			return nil, errors.New("INPUT_REQUIRED")
		}
		return session.Act(ctx, *a.Input)
	default:
		return nil, errors.New("UNKNOWN_DEVICE_ACTION")
	}
}
