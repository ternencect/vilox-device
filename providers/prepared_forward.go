package providers

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilox-io/vilox-device/contracts"
	"github.com/vilox-io/vilox-device/proxyroute"
)

// A prepared Harmony session uses two fixed device listeners through one host
// forward each. Only an exact tuple registered by this process may be reused.
const (
	HarmonyNativeDevicePort = 37191
	HarmonyUiTestDevicePort = 37192
)

type preparedForward struct {
	target string
	host   int
	device int
}

// forwardOwner keeps the routes one Engine process published. It lives on the
// registry so a per-transport PlatformProvider copy reaches the same routes.
type forwardOwner struct {
	mu       sync.Mutex
	forwards map[string][]preparedForward
}

// HDCInventory reads the host forward table through this device. HDC's host
// forward namespace is shared, so callers always match the full tuple before
// removing anything.
func (p *PlatformProvider) HDCInventory(ctx context.Context, target string) ([]proxyroute.Mapping, error) {
	raw, err := Run(ctx, Command{Tool: p.Tool, Args: []string{"-t", target, "fport", "ls"}, Timeout: 5 * time.Second})
	if err != nil {
		return nil, err
	}
	if len(raw) >= 4<<20 {
		return nil, errors.New("HARMONY_PROXY_REVERSE_INVENTORY_INCOMPLETE")
	}
	return proxyroute.HDCInventory(raw, target)
}

// ForwardHarmony publishes the session's forward to one fixed device port.
// HDC forwards are host-wide. During an Engine handover, the preceding Engine
// can still own a host forward to the same device port.
func (p *PlatformProvider) ForwardHarmony(ctx context.Context, deviceID, target string, host, device int) (int, error) {
	if p.Name != "harmony" {
		return 0, errors.New("FORWARD_PLATFORM_UNSUPPORTED")
	}
	deviceNode := "tcp:" + strconv.Itoa(device)
	hostNode := "tcp:" + strconv.Itoa(host)
	binding := preparedForward{target: target, host: host, device: device}
	rows, err := p.HDCInventory(ctx, target)
	if err != nil {
		return 0, err
	}
	hostOccupied := false
	for _, row := range rows {
		if row.Direction != "forward" {
			continue
		}
		hostOccupied = hostOccupied || row.First == hostNode
		port, isTCP := forwardPort(row.First)
		existing := preparedForward{target: target, host: port, device: device}
		if isTCP && row.Target == target && row.Second == deviceNode && p.ownsForward(deviceID, existing) {
			if attempt := preparing(ctx, deviceID); attempt != nil {
				attempt.forwarder = p
				attempt.borrowed = append(attempt.borrowed, existing)
			}
			return port, nil
		}
	}
	if hostOccupied {
		return 0, errors.New("HARMONY_FORWARD_HOST_PORT_IN_USE")
	}
	raw, err := Run(ctx, Command{Tool: p.Tool, Args: []string{"-t", target, "fport", hostNode, deviceNode}})
	if err != nil {
		return 0, err
	}
	if bytes.Contains(raw, []byte("[Fail]")) {
		return 0, errors.New("HARMONY_FORWARD_PUBLISH_REFUSED")
	}
	p.rememberForward(deviceID, binding)
	if attempt := preparing(ctx, deviceID); attempt != nil {
		attempt.forwarder = p
		attempt.owned = append(attempt.owned, binding)
	}
	return host, nil
}

func forwardPort(node string) (int, bool) {
	value, ok := strings.CutPrefix(node, "tcp:")
	port, err := strconv.Atoi(value)
	return port, ok && err == nil && port > 0 && port <= 65535
}

// VerifyHarmonyForward reports whether the prepared Agent's exact host forward
// still reaches the fixed executor device port. Runs use it to distinguish a
// missing carrier from a native-protocol failure before admitting a batch.
func (p *PlatformProvider) VerifyHarmonyForward(ctx context.Context, d contracts.Device, device int) error {
	if p.Name != "harmony" {
		return errors.New("FORWARD_PLATFORM_UNSUPPORTED")
	}
	agent, err := p.Registry.Get(d)
	if err != nil {
		return err
	}
	endpoint, err := url.Parse(agent.BaseURL)
	if err != nil || endpoint.Port() == "" {
		return errors.New("HARMONY_FORWARD_ENDPOINT_INVALID")
	}
	hostNode := "tcp:" + endpoint.Port()
	deviceNode := "tcp:" + strconv.Itoa(device)
	rows, err := p.HDCInventory(ctx, d.DebugTarget)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.Target == d.DebugTarget && row.Direction == "forward" && row.First == hostNode && row.Second == deviceNode {
			return nil
		}
	}
	return errors.New("DEVICE_TRANSPORT_FORWARD_MISSING")
}

// PublishHarmonyForwards keeps the prepared endpoints across a WLAN save.
// HDC discards its host forwards when the device reassociates with the AP.
func (p *PlatformProvider) PublishHarmonyForwards(ctx context.Context, d contracts.Device) error {
	owner := &p.Registry.forwards
	owner.mu.Lock()
	bindings := append([]preparedForward(nil), owner.forwards[d.DeviceID]...)
	owner.mu.Unlock()
	for _, binding := range bindings {
		if binding.target != d.DebugTarget {
			continue
		}
		port, err := p.ForwardHarmony(ctx, d.DeviceID, binding.target, binding.host, binding.device)
		if err != nil {
			return err
		}
		if port != binding.host {
			return errors.New("HARMONY_FORWARD_HOST_PORT_CHANGED")
		}
	}
	return nil
}

// Reuse changes ownership only when the new preparation replaces the old
// one. Failed qualification therefore cannot remove a borrowed connection.
func (p *preparationAttempt) adoptForwards(old *Agent) {
	p.owned = append(p.owned, p.borrowed...)
	p.borrowed = nil
	if old != nil && old.preparation != nil {
		// A forward lost during a WLAN change may also have been freshly
		// published at the same host port. It belongs to the new binding.
		old.preparation.owned = slices.DeleteFunc(old.preparation.owned, func(binding preparedForward) bool {
			return slices.Contains(p.owned, binding)
		})
	}
}

func (p *PlatformProvider) releasePreparedForwards(ctx context.Context, deviceID string, owned []preparedForward) error {
	owner := &p.Registry.forwards
	owner.mu.Lock()
	var releasing []preparedForward
	kept := slices.DeleteFunc(owner.forwards[deviceID], func(binding preparedForward) bool {
		if !slices.Contains(owned, binding) {
			return false
		}
		releasing = append(releasing, binding)
		return true
	})
	if len(kept) == 0 {
		delete(owner.forwards, deviceID)
	} else {
		owner.forwards[deviceID] = kept
	}
	owner.mu.Unlock()
	var result error
	for _, binding := range releasing {
		result = errors.Join(result, p.releaseForward(ctx, binding))
	}
	return result
}

// ReleaseHarmonyForwards ends remaining routes when the provider closes.
func (p *PlatformProvider) ReleaseHarmonyForwards(ctx context.Context) error {
	owner := &p.Registry.forwards
	owner.mu.Lock()
	forwards := owner.forwards
	owner.forwards = nil
	owner.mu.Unlock()
	var result error
	for _, bindings := range forwards {
		for _, binding := range bindings {
			result = errors.Join(result, p.releaseForward(ctx, binding))
		}
	}
	return result
}

func (p *PlatformProvider) releaseForward(ctx context.Context, binding preparedForward) error {
	host, node := "tcp:"+strconv.Itoa(binding.host), "tcp:"+strconv.Itoa(binding.device)
	rows, err := p.HDCInventory(ctx, binding.target)
	if err != nil {
		return err
	}
	// HDC removes either direction by endpoint pair. After a WLAN change
	// the original tuple may already be absent or belong to another target.
	found := false
	for _, row := range rows {
		if row.First != host || row.Second != node {
			continue
		}
		if found || row.Direction != "forward" || row.Target != binding.target {
			return errors.New("HARMONY_FORWARD_DIRECTION_AMBIGUOUS")
		}
		found = true
	}
	if !found {
		return nil
	}
	raw, err := Run(ctx, Command{Tool: p.Tool, Args: []string{"-t", binding.target, "fport", "rm", host, node}, Timeout: 10 * time.Second})
	if err == nil && bytes.Contains(raw, []byte("[Fail]")) {
		return errors.New("HARMONY_FORWARD_RELEASE_REFUSED")
	}
	return err
}

func (p *PlatformProvider) rememberForward(deviceID string, binding preparedForward) {
	owner := &p.Registry.forwards
	owner.mu.Lock()
	if owner.forwards == nil {
		owner.forwards = map[string][]preparedForward{}
	}
	// A newly published tuple replaces this process's ownership record for the
	// same target and device port. Any earlier tuple is already absent from
	// the live inventory, or ForwardHarmony would have reused it.
	kept := owner.forwards[deviceID][:0]
	for _, existing := range owner.forwards[deviceID] {
		if existing.target == binding.target && existing.device == binding.device {
			continue
		}
		kept = append(kept, existing)
	}
	owner.forwards[deviceID] = append(kept, binding)
	owner.mu.Unlock()
}

func (p *PlatformProvider) ownsForward(deviceID string, binding preparedForward) bool {
	owner := &p.Registry.forwards
	owner.mu.Lock()
	defer owner.mu.Unlock()
	for _, existing := range owner.forwards[deviceID] {
		if existing == binding {
			return true
		}
	}
	return false
}
