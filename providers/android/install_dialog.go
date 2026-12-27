package android

import (
	"bytes"
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/vilox-io/vilox-device/providers"
)

const androidInstallVersionDowngradeMarker = "INSTALL_FAILED_VERSION_DOWNGRADE"
const androidInstallVersionDowngradeCode = "ANDROID_INSTALL_VERSION_DOWNGRADE"

// WindowManager exposes neither the PackageInstaller session that owns a
// vendor prompt nor a verified affirmative button. Never inject a tap. A
// focused installer is only a manual authorization hint on an install timeout.
var installFocus = regexp.MustCompile(`(?m)^[ \t]*mCurrentFocus=Window\{[0-9a-f]+ u([0-9]+) ([^}\s]+)\}[ \t]*\r?$`)

func installDialogFocused(windowDump, user string) bool {
	matches := installFocus.FindAllStringSubmatch(windowDump, -1)
	if len(matches) != 1 || matches[0][1] != user {
		return false
	}
	switch matches[0][2] {
	case "com.android.packageinstaller/com.android.packageinstaller.PackageInterceptActivity",
		"com.android.packageinstaller/com.android.packageinstaller.PackageInstallerActivity",
		"com.bbk.account/com.bbk.account.activity.AccountVerifyActivity",
		"com.miui.packageinstaller/com.miui.packageInstaller.ui.InstallerActivity":
		return true
	}
	return false
}

func runInstall(ctx context.Context, t *lifecycleTransport, id, user string, args []string,
	run func(context.Context, providers.Command) ([]byte, error)) ([]byte, error) {
	output, err := run(ctx, providers.Command{Tool: t.provider.Tool, Args: append([]string{"-t", id}, args...), Timeout: 2 * time.Minute})
	if downgrade := androidInstallVersionDowngradeError(output, err); downgrade != nil {
		return nil, downgrade
	}
	if err == nil && installSucceeded(output) {
		return output, nil
	}
	detail := string(output) + installFailureText(err)
	if strings.Contains(detail, "INSTALL_FAILED_ABORTED") || strings.Contains(detail, "INSTALL_FAILED_USER_RESTRICTED") ||
		strings.Contains(detail, "User rejected permissions") {
		return nil, &providers.CodedCause{Code: "ANDROID_INSTALL_AUTHORIZATION_REQUIRED", Cause: err}
	}
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		window, readErr := providers.Run(ctx, shellCommand(t, id, []string{"dumpsys", "window"}, 5*time.Second))
		if readErr == nil && installDialogFocused(string(window), user) {
			return nil, &providers.CodedCause{Code: "ANDROID_INSTALL_AUTHORIZATION_REQUIRED", Cause: err}
		}
	}
	return output, err
}

func androidInstallVersionDowngradeError(output []byte, err error) error {
	if androidInstallVersionDowngradeOutput(output) {
		cause := err
		if cause == nil {
			cause = errors.New(androidInstallVersionDowngradeMarker)
		}
		return &providers.CodedCause{Code: androidInstallVersionDowngradeCode, Cause: cause}
	}

	var commandError *providers.CommandError
	if !errors.As(err, &commandError) {
		return nil
	}
	if androidInstallVersionDowngradeOutput(commandError.Stdout) ||
		androidInstallVersionDowngradeOutput(commandError.Stderr) {
		return &providers.CodedCause{Code: androidInstallVersionDowngradeCode, Cause: err}
	}
	return nil
}

func androidInstallVersionDowngradeOutput(output []byte) bool {
	return bytes.Contains(output, []byte("Failure [INSTALL_FAILED_VERSION_DOWNGRADE:")) ||
		bytes.Contains(output, []byte("Failure [INSTALL_FAILED_VERSION_DOWNGRADE]"))
}
