package android

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/vilox-io/vilox-device/contracts"
	"github.com/vilox-io/vilox-device/providers"
)

func (p *Provider) installApp(ctx context.Context, d contracts.Device, r providers.AppRequest, t *lifecycleTransport, commands providers.AppCommands, batch bool) error {
	badging, err := t.validateApp(ctx, r.AppID, r.Artifact)
	if err != nil {
		return providers.RejectApp(err)
	}
	info, err := os.Stat(r.Artifact)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > 2<<30 {
		return providers.RejectApp(errors.New("APP_ARTIFACT_TYPE_OR_BUDGET"))
	}
	var version int64
	if batch {
		version, err = apkVersionCode(badging)
		if err != nil {
			return providers.RejectApp(err)
		}
	}
	id, user, err := p.userTransport(ctx, d, t, batch)
	if err != nil {
		return providers.RejectApp(err)
	}
	out, err := runInstall(ctx, t, id, user, androidAppInstallArgs(user, r.Artifact), commands.Run)
	if err != nil {
		return err
	}
	if !installSucceeded(out) {
		if batch {
			return fmt.Errorf("APP_FRESH_INSTALL_REJECTED %s", strings.TrimSpace(string(out)))
		}
		return errors.New(strings.TrimSpace(string(out)))
	}
	if batch {
		after, installed, err := androidInstalledVersionCode(ctx, t, user, r.AppID)
		if err != nil {
			return err
		}
		if !installed || after != version {
			return fmt.Errorf("APP_FRESH_VERSION_MISMATCH user %s installed versionCode %d after install, artifact versionCode %d", user, after, version)
		}
	}
	return nil
}

func androidAppInstallArgs(user, artifact string) []string {
	return []string{"install", "-r", "--user", user, "-g", artifact}
}

func androidAppReinstallArgs(user, artifact string) []string {
	return []string{"install", "--user", user, "-g", artifact}
}

// The Engine calls once per App in a device batch. A third-party APK may
// reuse a versionCode for different builds. Replace it in place once, without
// clearing data or allowing a downgrade, then verify the prepared user's copy.
func (p *Provider) EnsureAppFresh(ctx context.Context, d contracts.Device, appID, artifact string, commands providers.AppCommands) error {
	t, err := p.transport(d)
	if err != nil {
		return providers.RejectApp(err)
	}
	return p.installApp(ctx, d, providers.AppRequest{Action: "install", AppID: appID, Artifact: artifact}, t, commands, true)
}
