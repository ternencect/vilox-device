package android

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/vilox-io/vilox-device/contracts"
	"github.com/vilox-io/vilox-device/providers"
)

func (p *Provider) startNativeProducer(ctx context.Context, r contracts.PreparationRecord, transport *lifecycleTransport) error {
	user := providers.BindingString(r, "androidUserId")
	if !canonicalDecimal(user, 32, false) {
		return errors.New("ANDROID_PREPARATION_USER_BINDING_REQUIRED")
	}
	// The instrumentation runs inside the executor package's own process.
	// Starting a second instance against a wedged one is not deterministic:
	// the queued instance may never acquire its UiAutomation. A reprepare
	// therefore ends the package first — fresh prepares find nothing running
	// and this is a no-op, while recovery provably clears the dead listener's
	// process before the replacement starts.
	id, _, err := transport.forUser(ctx, user)
	if err != nil {
		return err
	}
	if err := p.stopExecutorPackage(ctx, transport, id, user); err != nil {
		return err
	}
	command := "exec am instrument --user " + shellWord(user) + " -e androidUserId " + shellWord(user) + " -w -r dev.vilox.mobile/.ViloxInstrumentation"
	if err := ctx.Err(); err != nil {
		return err
	}
	cleanup := transport.preparationCleanup(r)
	return p.Registry.Processes.StartObserved(providers.ProcessKey(r), p.Tool, []string{"-t", id, "shell", command},
		io.Discard, io.Discard, func(error) error { return cleanup() })
}

func (p *Provider) stopExecutorPackage(ctx context.Context, transport *lifecycleTransport, id, user string) error {
	out, err := providers.Run(ctx, shellCommand(transport, id, []string{"am", "force-stop", "--user", user, "dev.vilox.mobile"}, 30*time.Second))
	if err != nil {
		return err
	}
	if text := strings.TrimSpace(string(out)); text != "" && !strings.HasPrefix(text, "Success") {
		return errors.New("ANDROID_EXECUTOR_STOP_FAILED: " + text)
	}
	return nil
}
