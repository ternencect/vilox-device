package android

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilox-io/vilox-device/contracts"
	"github.com/vilox-io/vilox-device/providers"
)

// Android executor package versions are monotonic at build time because the
// platform refuses lower versionCodes as downgrades. Equality means this exact
// payload is already installed; finer executor identity is verified from the
// native source hash after the runner starts.
func (p *Provider) preparationInstall(ctx context.Context, r contracts.PreparationRecord, _ int, transport *lifecycleTransport) (providers.PreparationResult, error) {
	snapshot := providers.BindingString(r, "artifactSnapshot")
	info, err := os.Stat(snapshot)
	if err != nil {
		return providers.PreparationResult{}, err
	}
	if info.Size() > 128<<20 {
		return providers.PreparationResult{}, errors.New("ANDROID_EXECUTOR_APK_SIZE_LIMIT")
	}
	artifactVersion, err := androidAPKVersionCode(ctx, snapshot)
	if err != nil {
		return providers.PreparationResult{}, err
	}
	user := providers.BindingString(r, "androidUserId")
	installed, present, err := androidInstalledVersionCode(ctx, transport, user, "dev.vilox.mobile")
	if err != nil {
		return providers.PreparationResult{}, err
	}
	if present && installed > artifactVersion {
		return providers.PreparationResult{}, fmt.Errorf("ANDROID_EXECUTOR_NEWER: installed %d, requested %d; update the host", installed, artifactVersion)
	}
	matches := present && installed == artifactVersion
	expected, err := p.prepareSigning(ctx, r, snapshot, !matches)
	if err != nil {
		return providers.PreparationResult{}, err
	}
	if matches {
		return providers.PreparationResult{}, p.verifyInstalledSignature(ctx, transport, r, expected)
	}
	id, _, err := transport.forUser(ctx, user)
	if err != nil {
		return providers.PreparationResult{}, err
	}
	out, err := runInstall(ctx, transport, id, user, []string{"install", "-r", "--user", user, snapshot}, providers.Run)
	if err != nil {
		if androidSignatureConflict(installFailureText(err)) {
			return providers.PreparationResult{}, androidSignatureMigrationError(r, errors.New(androidExecutorSignatureMismatch))
		}
		return providers.PreparationResult{}, err
	}
	if !installSucceeded(out) {
		if androidSignatureConflict(string(out)) {
			return providers.PreparationResult{}, androidSignatureMigrationError(r, errors.New(androidExecutorSignatureMismatch))
		}
		return providers.PreparationResult{}, errors.New(strings.TrimSpace(string(out)))
	}
	after, present, err := androidInstalledVersionCode(ctx, transport, user, "dev.vilox.mobile")
	if err != nil {
		return providers.PreparationResult{}, err
	}
	if !present || after != artifactVersion {
		return providers.PreparationResult{}, fmt.Errorf("ANDROID_EXECUTOR_VERSION_MISMATCH installed versionCode %d after install, artifact versionCode %d", after, artifactVersion)
	}
	if err := p.verifyInstalledSignature(ctx, transport, r, expected); err != nil {
		return providers.PreparationResult{}, err
	}
	return providers.PreparationResult{}, nil
}

const androidExecutorSignatureMismatch = "ANDROID_EXECUTOR_SIGNATURE_MISMATCH"

func androidSignatureMigrationError(record contracts.PreparationRecord, cause error) error {
	if record.WorkspaceID == "" {
		return fmt.Errorf("%w: use the original Android executor signing identity to upgrade in place", cause)
	}
	target := "--workspace " + shellWord(record.WorkspaceID) + " --device-id " + shellWord(record.DeviceID)
	return fmt.Errorf("%w dev.vilox.mobile uses a different signing key. Use the original key to upgrade in place. "+
		"Switching keys requires a manual uninstall. This deletes the app's data and revokes its permissions for the current Android user. "+
		"Only if you accept this, run\nvilox app uninstall %s --app-id dev.vilox.mobile\n"+
		"After it succeeds, prepare again. For the bundled APK, run\nvilox device prepare %s",
		cause, target, target)
}

// A cross-key executor update is a package-manager refusal, not a device
// failure. Report the ownership decision explicitly and never uninstall on the
// user's behalf: uninstalling the executor discards the trust decision they
// already made for that package.
func androidSignatureConflict(output string) bool {
	return strings.Contains(output, "INSTALL_FAILED_UPDATE_INCOMPATIBLE") ||
		strings.Contains(output, "INSTALL_PARSE_FAILED_INCONSISTENT_CERTIFICATES") ||
		strings.Contains(output, "signatures do not match previously installed version")
}

func installFailureText(err error) string {
	var failure *providers.CommandError
	if errors.As(err, &failure) {
		return string(failure.Stdout) + string(failure.Stderr)
	}
	return ""
}

func androidAPKVersionCode(ctx context.Context, artifact string) (int64, error) {
	tool, err := androidAAPT()
	if err != nil {
		return 0, err
	}
	out, err := providers.Run(ctx, providers.Command{Tool: tool, Args: []string{"dump", "badging", artifact}, Timeout: 30 * time.Second})
	if err != nil {
		return 0, err
	}
	return apkVersionCode(out)
}

func apkVersionCode(out []byte) (int64, error) {
	for line := range strings.Lines(string(out)) {
		if !strings.HasPrefix(line, "package: ") {
			continue
		}
		for _, field := range strings.Fields(line) {
			if value, ok := strings.CutPrefix(field, "versionCode='"); ok {
				code, err := strconv.ParseInt(strings.TrimSuffix(value, "'"), 10, 32)
				if err != nil {
					return 0, errors.New("ANDROID_APK_VERSION_INVALID")
				}
				return code, nil
			}
		}
	}
	return 0, errors.New("ANDROID_APK_VERSION_MISSING")
}

func androidAAPT() (string, error) {
	home := os.Getenv("ANDROID_HOME")
	if home == "" {
		if userHome, err := os.UserHomeDir(); err == nil {
			home = filepath.Join(userHome, "Android", "sdk")
		}
	}
	if home == "" {
		return "", errors.New("ANDROID_HOME_REQUIRED")
	}
	entries, err := os.ReadDir(filepath.Join(home, "build-tools"))
	if err != nil {
		return "", err
	}
	best := ""
	bestVersion := []int{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		version := []int{}
		valid := true
		for _, part := range strings.Split(entry.Name(), ".") {
			number, err := strconv.Atoi(part)
			if err != nil {
				valid = false
				break
			}
			version = append(version, number)
		}
		if !valid {
			continue
		}
		candidate := filepath.Join(home, "build-tools", entry.Name(), "aapt")
		if info, err := os.Stat(candidate); err != nil || info.IsDir() {
			continue
		}
		if len(bestVersion) == 0 || compareVersions(version, bestVersion) > 0 {
			best = candidate
			bestVersion = version
		}
	}
	if best == "" {
		return "", errors.New("ANDROID_AAPT_MISSING")
	}
	return best, nil
}

func compareVersions(left, right []int) int {
	for index := 0; index < len(left) && index < len(right); index++ {
		if left[index] != right[index] {
			return left[index] - right[index]
		}
	}
	return len(left) - len(right)
}

// The active package and this user's installation state must come from
// the same package block. Dumps can also contain disabled system copies,
// resolver entries and other users with the very same package name.
func androidInstalledVersionCode(ctx context.Context, t *lifecycleTransport, user, app string) (int64, bool, error) {
	id, _, err := t.forUser(ctx, user)
	if err != nil {
		return 0, false, err
	}
	out, err := providers.Run(ctx, shellCommand(t, id, []string{"dumpsys", "package", app}, 30*time.Second))
	if err != nil {
		if strings.TrimSpace(installFailureText(err)) == "Unable to find package: "+app {
			return 0, false, nil
		}
		return 0, false, err
	}
	active, found, installed := false, false, false
	version := int64(-1)
	for line := range strings.Lines(string(out)) {
		text := strings.TrimSpace(line)
		if text == "" {
			continue
		}
		if !active {
			active = text == "Packages:"
			continue
		}
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
			break
		}
		if strings.HasPrefix(text, "Package [") {
			if found {
				break
			}
			found = strings.HasPrefix(text, "Package ["+app+"]")
			continue
		}
		if !found {
			continue
		}
		if code, ok := strings.CutPrefix(text, "versionCode="); ok {
			field, _, _ := strings.Cut(code, " ")
			version, err = strconv.ParseInt(field, 10, 64)
			if err != nil {
				return 0, false, err
			}
		}
		if state, ok := strings.CutPrefix(text, "User "+user+":"); ok {
			installed = slices.Contains(strings.Fields(state), "installed=true")
		}
	}
	if !installed {
		return 0, false, nil
	}
	if version < 0 {
		return 0, false, errors.New("ANDROID_INSTALLED_VERSION_MISSING")
	}
	return version, true, nil
}
