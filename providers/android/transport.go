package android

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/vilox-io/vilox-device/contracts"
	"github.com/vilox-io/vilox-device/providers"
)

// A network address can be reassigned to another phone between adb calls.
// Lifecycle commands select one observed ADB transport and never fall back to
// the address. Native RPC ownership is carried by the execution session.
//
// The transport id is an ADB server session handle, not device identity: a
// USB reconnect or wireless renegotiation replaces it while the target stays
// stable. The transport therefore never carries an id forward; every use
// resolves the target's current handle against the live inventory first.
type lifecycleTransport struct {
	provider *Provider
	target   string
	identity string
}

func (p *Provider) userTransport(ctx context.Context, d contracts.Device, t *lifecycleTransport, requirePrepared bool) (string, string, error) {
	var expected string
	if requirePrepared || d.PreparationID != "" || d.SessionID != "" {
		user, err := p.preparedAndroidUser(ctx, d)
		if err != nil {
			return "", "", err
		}
		expected = user
	}
	return t.forUser(ctx, expected)
}

// A prepared operation must match both the executor user and the live user.
func (p *Provider) preparedAndroidUser(ctx context.Context, d contracts.Device) (string, error) {
	if d.Platform != "android" || d.DeviceID == "" || d.PreparationID == "" || d.SessionID == "" {
		return "", errors.New("ANDROID_PREPARATION_USER_BINDING_REQUIRED")
	}
	agent, err := p.Registry.Get(d)
	if err != nil {
		return "", err
	}
	if agent.ConfigurationPreparationID != d.PreparationID {
		return "", errors.New("ANDROID_PREPARATION_USER_BINDING_REQUIRED")
	}
	user := agent.AndroidUserID
	if !canonicalDecimal(user, 32, false) {
		return "", errors.New("ANDROID_PREPARATION_USER_BINDING_REQUIRED")
	}
	return user, nil
}

// Listeners and native attachments can return before their first ADB
// command. Check availability at attachment as well as at later dispatch.
func (p *Provider) pinTransport(ctx context.Context, d contracts.Device) (*lifecycleTransport, error) {
	t, err := p.transport(d)
	if err != nil {
		return nil, err
	}
	if _, err := t.currentID(ctx); err != nil {
		return nil, err
	}
	return t, nil
}

func (p *Provider) transport(d contracts.Device) (*lifecycleTransport, error) {
	kind, err := identityKind(d.PlatformIdentityRef)
	if err != nil || d.Platform != "android" || d.Kind != kind || d.DebugTarget == "" || strings.ContainsAny(d.DebugTarget, " \t\r\n") {
		return nil, errors.New("ANDROID_LIFECYCLE_HARDWARE_BINDING_REQUIRED")
	}
	return &lifecycleTransport{provider: p, target: d.DebugTarget, identity: d.PlatformIdentityRef}, nil
}

// currentID resolves the pinned target against the live inventory. Selection
// stays exact-match on the target observed at attachment; a lost, offline or
// unauthorized carrier is a distinct error, never a silent reselection.
func (t *lifecycleTransport) currentID(ctx context.Context) (string, error) {
	raw, err := providers.Run(ctx, providers.Command{Tool: t.provider.Tool, Args: []string{"devices", "-l"}, Timeout: 5 * time.Second})
	if err != nil {
		return "", err
	}
	id, err := currentTransportID(string(raw), t.target)
	if err != nil {
		return "", err
	}
	identity, _, err := t.provider.runtimeIdentity(ctx, "-t", id)
	if err != nil {
		return "", err
	}
	if identity != t.identity {
		return "", errors.New("ANDROID_ADB_TRANSPORT_IDENTITY_MISMATCH")
	}
	return id, nil
}

func (p *Provider) runDevice(ctx context.Context, d contracts.Device, timeout time.Duration, args ...string) ([]byte, error) {
	t, err := p.transport(d)
	if err != nil {
		return nil, err
	}
	return t.run(ctx, args, timeout)
}

func (t *lifecycleTransport) run(ctx context.Context, args []string, timeout time.Duration) ([]byte, error) {
	id, err := t.currentID(ctx)
	if err != nil {
		return nil, err
	}
	pinned := append([]string{"-t", id}, args...)
	return providers.Run(ctx, providers.Command{Tool: t.provider.Tool, Args: pinned, Timeout: timeout})
}

func shellCommand(t *lifecycleTransport, id string, args []string, timeout time.Duration) providers.Command {
	words := make([]string, len(args))
	for n, arg := range args {
		words[n] = shellWord(arg)
	}
	return providers.Command{Tool: t.provider.Tool, Args: []string{"-t", id, "shell", strings.Join(words, " ")}, Timeout: timeout}
}

func (t *lifecycleTransport) shell(ctx context.Context, args []string) ([]byte, error) {
	id, err := t.currentID(ctx)
	if err != nil {
		return nil, err
	}
	return providers.Run(ctx, shellCommand(t, id, args, 30*time.Second))
}
