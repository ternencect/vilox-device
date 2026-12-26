package main

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// installScript is the single source of the vilox-device installer. First
// install runs it from the release page; `vilox-device update` writes this
// embedded copy to a temporary file and executes it, so first install and
// update verify the release signature, check the archive, and switch
// ~/.vilox-device/bin/vilox-device to the installed version identically.
// The signing key and the SHA256SUMS verification live in the script; the
// private half exists only in the release pipeline and never ships here.
//
//go:embed install.sh
var installScript string

// update installs the newest signed vilox-device release, or the version in
// VILOX_DEVICE_VERSION, under ~/.vilox-device/versions and repoints the bin
// symlink. The running binary keeps working because the symlink switch is a
// rename over the old link; nothing in the process is replaced.
func update(ctx context.Context) error {
	dir, err := os.MkdirTemp("", "vilox-device-update")
	if err != nil {
		return fmt.Errorf("UPDATE_STAGE_FAILED: %w", err)
	}
	defer os.RemoveAll(dir)
	scriptPath := filepath.Join(dir, "install.sh")
	if err := os.WriteFile(scriptPath, []byte(installScript), 0o700); err != nil {
		return fmt.Errorf("UPDATE_STAGE_FAILED: %w", err)
	}
	// The script prints progress and failures to stderr; stdout stays JSON.
	cmd := exec.CommandContext(ctx, "sh", scriptPath)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("UPDATE_INSTALL_FAILED: %w", err)
	}
	return nil
}
