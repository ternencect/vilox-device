package android

import (
	"context"
	"errors"
	"github.com/vilox-io/vilox-device/contracts"
	"github.com/vilox-io/vilox-device/providers"
	"regexp"
	"strconv"
	"strings"
)

func appBadging(ctx context.Context, file string) ([]byte, string, error) {
	aapt, err := androidTool("aapt2")
	if err != nil {
		return nil, "", err
	}
	raw, err := providers.Run(ctx, providers.Command{Tool: aapt, Args: []string{"dump", "badging", file}})
	if err != nil {
		return nil, "", err
	}
	matches := regexp.MustCompile(`(?m)^package: name='([^']+)'`).FindAllSubmatch(raw, -1)
	if len(matches) != 1 || !packageID.MatchString(string(matches[0][1])) {
		return nil, "", errors.New("invalid APK package identity")
	}
	return raw, string(matches[0][1]), nil
}

// Read the selected OS, not the desktop architecture: Android device and
// emulator APKs share a format but need a compatible SDK and native ABI.
func (p *Provider) ValidateInstallArtifact(ctx context.Context, d contracts.Device, app, artifact string) error {
	t, err := p.transport(d)
	if err != nil {
		return err
	}
	_, err = t.validateApp(ctx, app, artifact)
	return err
}

func (t *lifecycleTransport) validateApp(ctx context.Context, app, artifact string) ([]byte, error) {
	if !packageID.MatchString(app) {
		return nil, errors.New("INSTALL_APP_ID_REQUIRED")
	}
	if artifact == "" {
		return nil, errors.New("INSTALL_ARTIFACT_REQUIRED")
	}
	badging, id, err := appBadging(ctx, artifact)
	if err != nil {
		return nil, err
	}
	if id != app {
		return nil, errors.New("APK_PACKAGE_IDENTITY_MISMATCH")
	}
	min := regexp.MustCompile(`(?m)^minSdkVersion:'([0-9]+)'\r?$`).FindSubmatch(badging)
	if len(min) != 2 {
		return nil, errors.New("missing APK minSdkVersion")
	}
	minimum, _ := strconv.Atoi(string(min[1]))
	sdk, err := t.shell(ctx, []string{"getprop", "ro.build.version.sdk"})
	if err != nil {
		return nil, err
	}
	actual, se := strconv.Atoi(strings.TrimSpace(string(sdk)))
	if se != nil || actual < 1 {
		return nil, errors.New("invalid Android target SDK")
	}
	if actual < minimum {
		return nil, errors.New("APK_MIN_SDK_NOT_SUPPORTED")
	}
	native := regexp.MustCompile(`(?m)^native-code: (.+)\r?$`).FindSubmatch(badging)
	if len(native) == 2 {
		supported, err := t.shell(ctx, []string{"getprop", "ro.product.cpu.abilist"})
		if err != nil {
			return nil, err
		}
		matches := regexp.MustCompile(`'([^']+)'`).FindAllSubmatch(native[1], -1)
		compatible := false
		for _, abi := range androidABIs(string(supported)) {
			for _, m := range matches {
				if string(m[1]) == abi {
					compatible = true
				}
			}
		}
		if !compatible {
			return nil, errors.New("APK_TARGET_ABI_MISMATCH")
		}
	}
	return badging, nil
}
