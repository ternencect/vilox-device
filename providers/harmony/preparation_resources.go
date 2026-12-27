package harmony

import (
	"context"
	"errors"
	"time"

	"github.com/vilox-io/vilox-device/contracts"
)

// The caller holds the preparation across one publication or WLAN change.
// The provider map lock is never held across HDC or listener shutdown.
func (p *Provider) lockPreparation(deviceID, preparationID, target string) (*editorCaptureService, error) {
	p.editorMu.Lock()
	service := p.editorServices[preparationID]
	p.editorMu.Unlock()
	if service == nil || service.device.DeviceID != deviceID || service.route.target != target {
		return nil, errors.New("HARMONY_EDITOR_BINDING_INVALID")
	}
	service.mu.Lock()
	if service.closed {
		service.mu.Unlock()
		return nil, errors.New("HARMONY_EDITOR_BINDING_INVALID")
	}
	return service, nil
}

func (p *Provider) publishPreparedRoutes(ctx context.Context, d contracts.Device) error {
	service, err := p.lockPreparation(d.DeviceID, d.PreparationID, d.DebugTarget)
	if err != nil {
		return err
	}
	defer service.mu.Unlock()
	if err := p.PublishHarmonyForwards(ctx, d); err != nil {
		return err
	}
	if !service.editorPublished {
		return errors.New("HARMONY_EDITOR_BINDING_INVALID")
	}
	_, err = p.publishReverse(ctx, service.route, true)
	return err
}

// ReleasePreparation ends only this preparation. A delayed workspace detach
// must not close a newer session on the same device.
func (p *Provider) ReleasePreparation(ctx context.Context, deviceID, preparationID string) error {
	p.editorMu.Lock()
	service := p.editorServices[preparationID]
	if service == nil || service.device.DeviceID != deviceID {
		p.editorMu.Unlock()
		return nil
	}
	delete(p.editorServices, preparationID)
	p.editorMu.Unlock()

	service.mu.Lock()
	defer service.mu.Unlock()
	service.closed = true
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	service.cancel()
	result := service.server.Shutdown(stop)
	if result != nil {
		result = errors.Join(result, service.server.Close())
	}
	if service.launcher != "" {
		result = errors.Join(result, p.Registry.Processes.StopAndWait(stop, service.launcher))
	}
	// The extension must receive its preparation-specific close before the
	// exact host forward it listens through is removed.
	if service.bridge != nil {
		result = errors.Join(result, p.closeBridge(stop, service.route.target, *service.bridge))
	}
	if service.material != "" {
		if err := p.verifyWLANPhone(stop, service.device); err != nil {
			result = errors.Join(result, err)
		} else {
			_, err := p.runShellScript(stop, service.device, "rm -f "+word(service.material))
			result = errors.Join(result, err)
		}
	}
	if service.editorPublished {
		result = errors.Join(result, p.removeReverse(stop, service.route))
	}
	return result
}

func (p *Provider) Close(ctx context.Context) error {
	p.editorMu.Lock()
	services := make([]*editorCaptureService, 0, len(p.editorServices))
	for _, service := range p.editorServices {
		services = append(services, service)
	}
	p.editorMu.Unlock()
	var result error
	for _, service := range services {
		result = errors.Join(result, p.ReleasePreparation(ctx, service.device.DeviceID, service.preparationID))
	}
	return errors.Join(result, p.ReleaseHarmonyForwards(ctx))
}
