package android

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/vilox-io/vilox-device/contracts"
	"github.com/vilox-io/vilox-device/providers"
)

func parseApps(raw []byte) ([]contracts.InstalledApp, error) {
	apps := []contracts.InstalledApp{}
	seen := map[string]bool{}
	// Android's platform package is named "android". Inventory must include
	// it even though user-app install/launch validation requires dotted IDs.
	inventoryID := regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z0-9_]+)*$`)
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		id := strings.TrimPrefix(strings.TrimSpace(line), "package:")
		if !strings.HasPrefix(strings.TrimSpace(line), "package:") || !inventoryID.MatchString(id) || seen[id] {
			return nil, errors.New("invalid Android package inventory")
		}
		seen[id] = true
		apps = append(apps, contracts.InstalledApp{AppID: id})
	}
	sort.Slice(apps, func(i, j int) bool { return apps[i].AppID < apps[j].AppID })
	return apps, nil
}

func (p *Provider) Apps(ctx context.Context, d contracts.Device) (contracts.AppInventory, error) {
	t, err := p.transport(d)
	if err != nil {
		return contracts.AppInventory{}, err
	}
	raw, err := t.shell(ctx, []string{"pm", "list", "packages", "--user", "current"})
	if err != nil {
		return contracts.AppInventory{}, err
	}
	apps, err := parseApps(raw)
	if err != nil {
		return contracts.AppInventory{}, err
	}
	return contracts.AppInventory{DeviceID: d.DeviceID, Apps: apps, Scope: "current-user-installed-packages", Complete: true, Source: "adb-package-manager", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)}, nil
}

func (p *Provider) AppArtifactIdentity(ctx context.Context, d contracts.Device, file string) (string, error) {
	_, app, err := appBadging(ctx, file)
	return app, err
}

func (p *Provider) ExecuteApp(ctx context.Context, d contracts.Device, r providers.AppRequest, commands providers.AppCommands) error {
	if err := providers.ValidateAppRequest(r); err != nil {
		return providers.RejectApp(err)
	}
	t, err := p.transport(d)
	if err != nil {
		return providers.RejectApp(err)
	}
	if r.Action == "install" {
		return p.installApp(ctx, d, r, t, commands, false)
	}
	id, user, err := p.userTransport(ctx, d, t, false)
	if err != nil {
		return providers.RejectApp(err)
	}
	var args []string
	switch r.Action {
	case "uninstall":
		args = []string{"pm", "uninstall", "--user", user, r.AppID}
	case "terminate":
		args = []string{"am", "force-stop", "--user", user, r.AppID}
	case "open-url":
		args = openURLArgs(user, r)
	case "launch":
		raw, err := providers.Run(ctx, shellCommand(t, id, []string{"cmd", "package", "resolve-activity", "--brief", "--user", user,
			"-a", "android.intent.action.MAIN", "-c", "android.intent.category.LAUNCHER", "-p", r.AppID}, 30*time.Second))
		if err != nil {
			return providers.RejectApp(err)
		}
		component := ""
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, r.AppID+"/") && regexp.MustCompile(`^[A-Za-z0-9_.$]+/[A-Za-z0-9_.$]+$`).MatchString(line) {
				if component != "" {
					return providers.RejectApp(errors.New("ANDROID_LAUNCH_COMPONENT_AMBIGUOUS"))
				}
				component = line
			}
		}
		if component == "" {
			return providers.RejectApp(errors.New("ANDROID_APP_NOT_LAUNCHABLE"))
		}
		// Preserve the Home launcher intent, including task-reset semantics.
		// A component-only start changes the Intent received by the App.
		args = []string{"am", "start", "-W", "--user", user, "-a", "android.intent.action.MAIN",
			"-c", "android.intent.category.LAUNCHER", "-f", "0x10200000", "-n", component}
	}
	command := shellCommand(t, id, args, 30*time.Second)
	raw, err := commands.Run(ctx, command)
	if err != nil {
		var platformErr *providers.CommandError
		if r.Action == "open-url" && errors.As(err, &platformErr) && platformErr.ContextErr == nil &&
			platformErr.Signal == nil && platformErr.ExitCode == 1 && platformErr.OutputComplete {
			if terminal, _ := p.InterpretAppFailure(r, platformErr.Stdout, platformErr.Stderr); terminal != nil {
				return terminal
			}
		}
		return err
	}
	if r.Action == "uninstall" && strings.TrimSpace(string(raw)) != "Success" || r.Action == "terminate" && strings.TrimSpace(string(raw)) != "" || (r.Action == "launch" || r.Action == "open-url") && !strings.Contains(string(raw), "Status: ok") {
		return errors.New("unexpected Android App tool response")
	}
	return nil
}

func openURLArgs(user string, r providers.AppRequest) []string {
	return []string{"am", "start", "-W", "--user", user, "-a", "android.intent.action.VIEW", "-d", r.URL, "-p", r.AppID}
}

var openURLIntent = regexp.MustCompile(`^Intent \{ act=android\.intent\.action\.VIEW dat=([^[:space:]{}]+) pkg=([a-zA-Z0-9_.-]+) \}$`)

// The package-bound ActivityManager response can positively reject the exact
// open before starting an Activity. A generic adb exit code cannot.
func (p *Provider) InterpretAppFailure(r providers.AppRequest, stdout, stderr []byte) (*providers.AppTerminalError, error) {
	lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(string(stdout), "\r\n", "\n"), "\n"), "\n")
	if len(stderr) != 0 || len(lines) != 2 || !strings.HasPrefix(lines[0], "Starting: ") {
		return nil, errors.New("unexpected Android App open-url response")
	}
	intent := openURLIntent.FindStringSubmatch(strings.TrimPrefix(lines[0], "Starting: "))
	if len(intent) != 3 || intent[2] != r.AppID || lines[1] != "Error: Activity not started, unable to resolve Intent { act=android.intent.action.VIEW dat="+intent[1]+" flg=0x10000000 pkg="+r.AppID+" }" {
		return nil, errors.New("unexpected Android App open-url response")
	}
	return &providers.AppTerminalError{Code: "ANDROID_APP_URL_NOT_RESOLVED", Stdout: stdout, Stderr: stderr}, nil
}
