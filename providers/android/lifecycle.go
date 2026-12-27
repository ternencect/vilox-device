package android

import (
	"context"
	"errors"
	"github.com/vilox-io/vilox-device/contracts"
	"github.com/vilox-io/vilox-device/providers"
	"regexp"
	"strings"
	"time"
)

var packageID = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z0-9_]+)+$`)

func shellWord(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
func (p *Provider) shell(ctx context.Context, d contracts.Device, args []string) ([]byte, error) {
	if d.Platform != "android" || d.DebugTarget == "" || strings.ContainsAny(d.DebugTarget, " \t\r\n") {
		return nil, errors.New("ANDROID_EXPLICIT_DEBUG_TARGET_REQUIRED")
	}
	words := make([]string, len(args))
	for i, s := range args {
		words[i] = shellWord(s)
	}
	return providers.Run(ctx, providers.Command{Tool: p.Tool, Args: []string{"-s", d.DebugTarget, "shell", strings.Join(words, " ")}})
}

func (p *Provider) validateReset(ctx context.Context, d contracts.Device, r providers.ResetRequest) error {
	if !packageID.MatchString(r.App) {
		return errors.New("RESET_APP_SCOPE_REQUIRED")
	}
	switch r.Mode {
	case "app-data":
		return nil
	case "reinstall":
		return p.ValidateInstallArtifact(ctx, d, r.App, r.Artifact)
	default:
		return errors.New("RESET_UNSUPPORTED")
	}
}
func (p *Provider) Reset(ctx context.Context, d contracts.Device, request providers.ResetRequest) error {
	if err := p.validateReset(ctx, d, request); err != nil {
		return err
	}
	user, err := p.preparedAndroidUser(ctx, d)
	if err != nil {
		return err
	}
	transport, err := p.transport(d)
	if err != nil {
		return err
	}
	return resetOnTransport(ctx, transport, user, request)
}

func resetOnTransport(ctx context.Context, transport *lifecycleTransport, user string, request providers.ResetRequest) error {
	id, _, err := transport.forUser(ctx, user)
	if err != nil {
		return err
	}
	switch request.Mode {
	case "app-data":
		output, err := providers.Run(ctx, shellCommand(transport, id, []string{"pm", "clear", "--user", user, request.App}, 30*time.Second))
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(output)) != "Success" {
			return errors.New("pm clear did not return Success")
		}
		return nil
	case "reinstall":
		output, err := providers.Run(ctx, shellCommand(transport, id, []string{"pm", "uninstall", "--user", user, request.App}, 30*time.Second))
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(output)) != "Success" {
			return errors.New("pm uninstall did not return Success")
		}
		id, _, err = transport.forUser(ctx, user)
		if err != nil {
			return err
		}
		out, err := runInstall(ctx, transport, id, user, androidAppReinstallArgs(user, request.Artifact), providers.Run)
		if err != nil {
			return err
		}
		if !installSucceeded(out) {
			return errors.New("adb reinstall did not return Success")
		}
		return nil
	default:
		return errors.New("RESET_UNSUPPORTED")
	}
}
func installSucceeded(output []byte) bool {
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	return len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "Success"
}
