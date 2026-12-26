package device

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vilox-io/vilox-device/contracts"
	"github.com/vilox-io/vilox-device/errs"
	"github.com/vilox-io/vilox-device/providers"
)

// StableDeviceID is the engine-stable identity derived from the platform and
// its hardware identity reference. The same physical phone keeps this ID
// across carriers and Engine restarts.
func StableDeviceID(platform, identityRef string) string {
	sum := sha256.Sum256([]byte(platform + ":" + identityRef))
	return "device_" + hex.EncodeToString(sum[:])[:32]
}

// DiscoveryFailureSummary is one live inventory or endpoint failure. It never
// suppresses the devices verified beside it.
type DiscoveryFailureSummary struct {
	Platform    string `json:"platform"`
	DebugTarget string `json:"debugTarget,omitempty"`
	Source      string `json:"source"`
	Code        string `json:"code"`
	Message     string `json:"message"`
}

// Discover runs every provider's inventory in parallel and merges the
// results. onlyPlatform narrows the pass to one platform when non-empty.
// pinned maps a device ID to the debug target its live session is bound to;
// it keeps the active carrier first when a physical device appears on both
// USB and network. A nil pinned means no carrier is pinned.
func Discover(ctx context.Context, providersByPlatform map[string]providers.Provider, onlyPlatform string, pinned func(string) string) ([]contracts.Device, []DiscoveryFailureSummary, error) {
	platforms := make([]string, 0, len(providersByPlatform))
	for platform := range providersByPlatform {
		if onlyPlatform == "" || platform == onlyPlatform {
			platforms = append(platforms, platform)
		}
	}
	sort.Strings(platforms)
	type discoveryResult struct {
		report providers.Discovery
		err    error
	}
	results := make([]discoveryResult, len(platforms))
	var group sync.WaitGroup
	for i, platform := range platforms {
		group.Go(func() {
			results[i].report, results[i].err = providersByPlatform[platform].Discover(ctx)
		})
	}
	group.Wait()

	var result []contracts.Device
	var failures []DiscoveryFailureSummary
	var resultErr error
	physical := make(map[string]int)
	for i, platform := range platforms {
		report, err := results[i].report, results[i].err
		if err != nil {
			if len(report.Failures) == 0 {
				failures = append(failures, discoveryErrorFailure(platform, err))
			}
			resultErr = errors.Join(resultErr, err)
		}
		for _, failure := range report.Failures {
			failures = append(failures, discoveryFailureSummary(platform, failure))
		}
		for _, device := range report.Devices {
			if device.PlatformIdentityRef == "" {
				continue
			}
			if device.DeviceID == "" {
				device.DeviceID = StableDeviceID(device.Platform, device.PlatformIdentityRef)
			}
			device.Presence.Status = "present"
			device.Presence.CheckedAt = time.Now().UTC().Format(time.RFC3339Nano)
			if device.Kind == "physical" {
				if index, found := physical[device.DeviceID]; found {
					target := ""
					if pinned != nil {
						target = pinned(device.DeviceID)
					}
					result[index] = mergePhysicalCarriers(result[index], device, target)
					continue
				}
				physical[device.DeviceID] = len(result)
			}
			result = append(result, device)
		}
	}
	if len(result) == 0 {
		return nil, failures, resultErr
	}
	return result, failures, nil
}

// Put the active carrier first for both the device list and run snapshots.
// Keep a live preparation on its target. For a new session prefer the
// connected wireless target so plugging in a charging cable is harmless.
func mergePhysicalCarriers(current, other contracts.Device, pinned string) contracts.Device {
	if other.DebugTarget == pinned || (current.DebugTarget != pinned && Connection(other) == "network" && Connection(current) != "network") {
		current, other = other, current
	}
	current.Presence.Carriers = append(current.Presence.Carriers, other.Presence.Carriers...)
	return current
}

// Connection classifies a device's active transport from its carriers.
func Connection(device contracts.Device) string {
	for _, carrier := range device.Presence.Carriers {
		if carrier.State != "available" {
			continue
		}
		switch carrier.Kind {
		case "usb":
			return "usb"
		case "network", "wifi":
			return "network"
		case "local":
			return "local"
		}
	}
	if strings.Contains(device.DebugTarget, ":") {
		return "network"
	}
	if device.Kind == "simulator" {
		return "local"
	}
	return "usb"
}

func discoveryFailureSummary(platform string, failure providers.DiscoveryFailure) DiscoveryFailureSummary {
	message := failure.Message
	if message == "" {
		message = failure.Code
	}
	return DiscoveryFailureSummary{Platform: platform, DebugTarget: failure.DebugTarget, Source: failure.Source, Code: failure.Code, Message: message}
}

func discoveryErrorFailure(platform string, err error) DiscoveryFailureSummary {
	code := errs.CodeOf(err)
	if code == "" {
		code = "PLATFORM_DISCOVERY_UNAVAILABLE"
	}
	source := map[string]string{"android": "adb", "harmony": "hdc", "ios": "coredevice"}[platform]
	return DiscoveryFailureSummary{Platform: platform, Source: source, Code: code, Message: discoveryErrorMessage(err)}
}

// discoveryErrorMessage keeps the platform tool's own diagnostic for an
// inventory-wide failure, where no provider DiscoveryFailure exists. The
// code alone cannot distinguish a missing daemon from a refused connection.
func discoveryErrorMessage(err error) string {
	var failure *providers.CommandError
	if !errors.As(err, &failure) {
		return err.Error()
	}
	detail := strings.TrimSpace(string(failure.Stderr))
	if detail == "" {
		detail = strings.TrimSpace(string(failure.Stdout))
	}
	if detail == "" {
		return err.Error()
	}
	detail = strings.Join(strings.Fields(detail), " ")
	if runes := []rune(detail); len(runes) > 512 {
		detail = string(runes[:512]) + "…"
	}
	return detail
}
