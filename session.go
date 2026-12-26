package device

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/vilox-io/vilox-device/contracts"
	"github.com/vilox-io/vilox-device/lock"
	"github.com/vilox-io/vilox-device/providers"
)

// Client locates immutable executor artifacts. Each Open owns a separate
// registry so closing one device cannot stop another device's launchers.
type Client struct {
	Payload string
}

func (c Client) runtime(root string) *Runtime {
	return NewRuntime(root, c.Payload, filepath.Join(c.Payload, "native", "scrcpy-server"), filepath.Join(c.Payload, "bin", "vilox-ios-webinspector"))
}

func (c Client) List(ctx context.Context) ([]contracts.Device, []DiscoveryFailureSummary, error) {
	return Discover(ctx, c.runtime("").Platforms, "", nil)
}

type Session struct {
	mu       sync.Mutex
	runtime  *Runtime
	lease    *lock.Lease
	root     string
	target   contracts.Device
	platform providers.Provider
	sequence uint64
}

// Open acquires the host lock before any installation or launcher change.
func (c Client) Open(ctx context.Context, id string) (*Session, error) {
	devices, _, err := c.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, d := range devices {
		if d.DeviceID != id {
			continue
		}
		lease, err := lock.Acquire(id)
		if err != nil {
			return nil, err
		}
		root, err := os.MkdirTemp("", "vilox-device-")
		if err != nil {
			return nil, errors.Join(err, lease.Close())
		}
		rt := c.runtime(root)
		s := &Session{runtime: rt, lease: lease, root: root, target: d, platform: rt.Platforms[d.Platform]}
		prepared, _, err := providers.Prepare(ctx, s.platform, d, providers.Preparation{}, nil)
		if err != nil {
			return nil, errors.Join(err, s.Close())
		}
		s.target = prepared.Device
		return s, nil
	}
	return nil, errors.New("DEVICE_NOT_FOUND")
}

func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lease == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := s.runtime.Registry.Unbind(ctx, s.target.DeviceID)
	err = errors.Join(err, s.runtime.Close(ctx), os.RemoveAll(s.root), s.lease.Close())
	s.lease = nil
	return err
}

func (s *Session) begin() error {
	if !s.mu.TryLock() {
		return lock.ErrBusy
	}
	if s.lease == nil {
		s.mu.Unlock()
		return errors.New("DEVICE_SESSION_CLOSED")
	}
	return nil
}

func (s *Session) Observe(ctx context.Context, projection contracts.ObservationProjection) (providers.RawObservation, error) {
	if err := s.begin(); err != nil {
		return providers.RawObservation{}, err
	}
	defer s.mu.Unlock()
	return providers.ObserveStable(ctx, s.platform, s.target, projection, providers.CaptureOptions{Keyboard: true, FollowForeground: s.target.Platform == "ios"})
}

func (s *Session) Act(ctx context.Context, request ActRequest) (ActResult, error) {
	if err := s.begin(); err != nil {
		return ActResult{}, err
	}
	defer s.mu.Unlock()
	return ExecuteAction(ctx, s.platform, s.target, request, func() (string, error) {
		return s.nextSequence(), nil
	}, nil, nil)
}

func (s *Session) nextSequence() string {
	s.sequence++
	return strconv.FormatUint(s.sequence, 10)
}

func (s *Session) App(ctx context.Context, req providers.AppRequest) (string, error) {
	if err := s.begin(); err != nil {
		return "", err
	}
	defer s.mu.Unlock()
	if operation, params := NativeLaunch(s.target, req); operation != "" {
		if err := providers.ValidateAppRequest(req); err != nil {
			return "", err
		}
		reply, err := LaunchNative(ctx, s.platform, s.target, operation, s.nextSequence(), params)
		if err != nil {
			return "", err
		}
		if err := LaunchResult(reply); err != nil {
			return "", err
		}
		return req.AppID, nil
	}
	return ManageApp(ctx, s.platform, s.target, req)
}

func (s *Session) Apps(ctx context.Context) (contracts.AppInventory, error) {
	if err := s.begin(); err != nil {
		return contracts.AppInventory{}, err
	}
	defer s.mu.Unlock()
	m, ok := s.platform.(providers.AppManager)
	if !ok {
		return contracts.AppInventory{}, errors.New("APP_MANAGEMENT_UNSUPPORTED")
	}
	return m.Apps(ctx, s.target)
}
