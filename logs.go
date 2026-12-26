package device

import (
	"context"
	"errors"
	"os/exec"

	"github.com/vilox-io/vilox-device/contracts"
)

type LogTools struct {
	Android string
	Harmony string
	IOS     string
}

// Command constructs a platform log stream. The caller starts and waits for it.
func (tools LogTools) Command(ctx context.Context, d contracts.Device, since string) (*exec.Cmd, error) {
	target := d.DebugTarget
	if target == "" {
		return nil, errors.New("DEVICE_LOGS_UNSUPPORTED")
	}
	switch d.Platform {
	case "android":
		if tools.Android == "" {
			return nil, errors.New("DEVICE_LOGS_UNSUPPORTED")
		}
		args := []string{"-s", target, "logcat", "-v", "threadtime"}
		// Without -T logcat replays the whole ring buffer since boot first.
		if since == "" {
			since = "1"
		}
		args = append(args, "-T", since)
		return exec.CommandContext(ctx, tools.Android, args...), nil
	case "harmony":
		if tools.Harmony == "" {
			return nil, errors.New("DEVICE_LOGS_UNSUPPORTED")
		}
		return exec.CommandContext(ctx, tools.Harmony, "-t", target, "shell", "hilog"), nil
	case "ios":
		if d.Kind != "simulator" || tools.IOS == "" {
			return nil, errors.New("DEVICE_LOGS_UNSUPPORTED")
		}
		args := []string{"simctl", "spawn", target, "log", "stream", "--style", "compact"}
		if since != "" {
			args = append(args, "--start", since)
		}
		return exec.CommandContext(ctx, tools.IOS, args...), nil
	default:
		return nil, errors.New("DEVICE_LOGS_UNSUPPORTED")
	}
}
