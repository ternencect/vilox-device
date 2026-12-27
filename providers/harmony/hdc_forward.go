package harmony

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/vilox-io/vilox-device/providers"
	"github.com/vilox-io/vilox-device/proxyroute"
)

func (p *Provider) proxyInventory(ctx context.Context, target string) ([]proxyroute.Mapping, error) {
	return p.HDCInventory(ctx, target)
}

// `fport rm` is tuple-based and also removes reverse tasks, so an identical
// non-forward tuple would be deleted instead of this device's forward.
func streamForwardPresent(rows []proxyroute.Mapping, target, local, remote string) (bool, error) {
	found := false
	for _, row := range rows {
		if row.First != local || row.Second != remote {
			continue
		}
		if row.Direction != "forward" || row.Target != target || found {
			return false, errors.New("HARMONY_FORWARD_DIRECTION_AMBIGUOUS")
		}
		found = true
	}
	return found, nil
}

// HDC removes either direction by the endpoint pair. Keep the exact target,
// direction and endpoints together from successful publication to release.
type harmonyReverseRoute struct {
	target, deviceNode, hostNode string
}

func (p *Provider) reversePresent(ctx context.Context, r harmonyReverseRoute) (bool, error) {
	rows, err := p.proxyInventory(ctx, r.target)
	if err != nil {
		return false, err
	}
	found := false
	for _, row := range rows {
		if row.First != r.deviceNode {
			continue
		}
		if row.Second == r.hostNode {
			if row.Target != r.target || row.Direction != "reverse" || found {
				return false, errors.New("HARMONY_REVERSE_DIRECTION_AMBIGUOUS")
			}
			found = true
		} else if row.Target == r.target && row.Direction == "reverse" {
			return false, errors.New("HARMONY_REVERSE_DEVICE_PORT_IN_USE")
		}
	}
	return found, nil
}

func (p *Provider) publishReverse(ctx context.Context, route harmonyReverseRoute, owned bool) (bool, error) {
	present, err := p.reversePresent(ctx, route)
	if err != nil {
		return false, err
	}
	if present {
		if !owned {
			return false, errors.New("HARMONY_REVERSE_DEVICE_PORT_IN_USE")
		}
		return false, nil
	}
	raw, err := providers.Run(ctx, providers.Command{Tool: p.Tool, Args: []string{"-t", route.target, "rport", route.deviceNode, route.hostNode}, Timeout: 10 * time.Second})
	var failure *providers.CommandError
	if errors.As(err, &failure) {
		raw = failure.Stdout
	}
	if bytes.Contains(raw, []byte("[Fail]")) {
		return false, errors.New("HARMONY_PROXY_REVERSE_PUBLISH_REFUSED")
	}
	if err == nil {
		present, err = p.reversePresent(ctx, route)
		if err == nil {
			if !present {
				return false, errors.New("HARMONY_REVERSE_FORWARD_MISSING")
			}
			return true, nil
		}
	}
	// A lost command reply may follow publication. Only the exact tuple
	// absent before dispatch can belong to this call.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return false, errors.Join(err, p.removeReverse(cleanup, route))
}

func (p *Provider) removeReverse(ctx context.Context, route harmonyReverseRoute) error {
	present, err := p.reversePresent(ctx, route)
	if err != nil || !present {
		return err
	}
	raw, err := p.runHarmonyFPort(ctx, route.target, "rm", route.deviceNode, route.hostNode)
	if err != nil {
		return err
	}
	if bytes.Contains(raw, []byte("[Fail]")) {
		return errors.New("HARMONY_PROXY_REVERSE_REMOVE_FAILED")
	}
	return nil
}
