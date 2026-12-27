package android

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/vilox-io/vilox-device/providers"
)

// Resolve the user on the very handle that will execute the command. An
// unprepared App manager has no prior binding and uses the current user.
func (t *lifecycleTransport) forUser(ctx context.Context, expected string) (string, string, error) {
	id, err := t.currentID(ctx)
	if err != nil {
		return "", "", err
	}
	out, err := providers.Run(ctx, shellCommand(t, id, []string{"am", "get-current-user"}, 30*time.Second))
	if err != nil {
		return "", "", err
	}
	user := strings.TrimSpace(string(out))
	if !canonicalDecimal(user, 32, false) {
		return "", "", errors.New("invalid Android current user")
	}
	if expected != "" && user != expected {
		return "", "", errors.New("ANDROID_PREPARATION_USER_CHANGED")
	}
	return id, user, nil
}
