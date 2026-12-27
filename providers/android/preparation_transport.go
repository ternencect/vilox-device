package android

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/vilox-io/vilox-device/contracts"
	"github.com/vilox-io/vilox-device/providers"
)

type temporarySetting struct{ name, value string }

var (
	stayAwake   = temporarySetting{"stay_on_while_plugged_in", "7"}
	hideDialogs = temporarySetting{"hide_error_dialogs", "1"}
)

func (t *lifecycleTransport) setTemporarySetting(ctx context.Context, r contracts.PreparationRecord, setting temporarySetting) error {
	id, _, err := t.forUser(ctx, providers.BindingString(r, "androidUserId"))
	if err != nil {
		return err
	}
	name, value := setting.name, setting.value
	raw, err := providers.Run(ctx, shellCommand(t, id, []string{"settings", "get", "global", name}, 30*time.Second))
	if err != nil {
		return err
	}
	original := strings.TrimSpace(string(raw))
	if original == value {
		return nil
	}
	if original != "null" && !canonicalDecimal(original, 32, false) {
		return errors.New("ANDROID_GLOBAL_SETTING_INVALID")
	}
	// Record before dispatch: cancellation can race the write receipt.
	r.Bindings[name] = original
	_, err = providers.Run(ctx, shellCommand(t, id, []string{"settings", "put", "global", name, value}, 30*time.Second))
	return err
}

// Freeze only this preparation's changes before handing them to the launcher.
// Read and compare on the same shell as the restore. Leave user edits alone.
func (t *lifecycleTransport) preparationCleanup(r contracts.PreparationRecord) func() error {
	var actions []string
	if path := providers.BindingString(r, "appCommandPath"); path != "" {
		actions = append(actions, "rm -f "+shellWord(path)+" "+shellWord(path+".tmp")+" || failed=1")
	}
	for _, setting := range []temporarySetting{hideDialogs, stayAwake} {
		name, written := setting.name, setting.value
		original := providers.BindingString(r, name)
		if original == "" {
			continue
		}
		command := "settings delete global " + name
		if original != "null" {
			command = "settings put global " + name + " " + shellWord(original)
		}
		actions = append(actions, "if ! value=$(settings get global "+name+"); then failed=1; "+
			"elif [ \"$value\" = "+shellWord(written)+" ]; then "+command+" || failed=1; fi")
	}
	return func() error {
		if len(actions) == 0 {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := t.run(ctx, []string{"shell", "failed=0; " + strings.Join(actions, "; ") + "; exit $failed"}, 5*time.Second)
		return err
	}
}
