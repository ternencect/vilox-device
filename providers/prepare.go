package providers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/vilox-io/vilox-device/contracts"
)

// PreparationReleaser owns the platform's teardown order, including the
// launcher. Providers without private resources use the registry process key.
type PreparationReleaser interface {
	ReleasePreparation(ctx context.Context, deviceID, preparationID string) error
}

type preparationKey struct{}

// Only the steps of this Prepare see the candidate. The registry keeps the
// previous binding until every step, including control probes, succeeds.
type preparationAttempt struct {
	deviceID, preparationID, processKey string
	registry                            *AgentRegistry
	provider                            PreparationReleaser
	agent                               *Agent
	forwarder                           *PlatformProvider
	owned, borrowed                     []preparedForward
}

func preparing(ctx context.Context, deviceID string) *preparationAttempt {
	p, _ := ctx.Value(preparationKey{}).(*preparationAttempt)
	if p != nil && p.deviceID == deviceID {
		return p
	}
	return nil
}

func (p *preparationAttempt) release(ctx context.Context) error {
	var err error
	if p.agent != nil {
		err = p.agent.Close(ctx)
	}
	if p.provider != nil {
		err = errors.Join(err, p.provider.ReleasePreparation(ctx, p.deviceID, p.preparationID))
	} else if p.registry != nil {
		err = errors.Join(err, p.registry.Processes.StopAndWait(ctx, p.processKey))
	}
	if p.forwarder != nil {
		err = errors.Join(err, p.forwarder.releasePreparedForwards(ctx, p.deviceID, p.owned))
	}
	return err
}

// Prepare plans and executes a device's recorded preparation steps and
// assembles the execution connection the Engine keeps in this process.
// progress reports each step twice: once as it starts and once when it
// completes, with any step error attached to the completion report.
func Prepare(ctx context.Context, adapter Provider, device contracts.Device, input Preparation, progress func(string, bool, error)) (prepared Prepared, launcherExit LauncherExit, resultErr error) {
	if err := ctx.Err(); err != nil {
		return Prepared{}, nil, err
	}
	var id [16]byte
	rand.Read(id[:])
	record := contracts.PreparationRecord{
		PreparationID:   "prepare_" + hex.EncodeToString(id[:]),
		WorkspaceID:     input.WorkspaceID,
		DeviceID:        device.DeviceID,
		Kind:            "native",
		State:           "preparing",
		BaseDevice:      device,
		CandidateDevice: device,
		Bindings:        map[string]any{},
		Parameters:      map[string]any{},
		CreatedAt:       time.Now().UTC().Format(time.RFC3339Nano),
		UpdatedAt:       time.Now().UTC().Format(time.RFC3339Nano),
	}
	record, err := adapter.PlanPreparation(ctx, record, input)
	if err != nil {
		return Prepared{}, nil, err
	}
	directories, _ := adapter.(PreparationDirectories)
	if directories != nil {
		if err := directories.RecordPreparation(device.DeviceID, record.PreparationID); err != nil {
			return Prepared{}, nil, err
		}
	}
	attempt := &preparationAttempt{
		deviceID: device.DeviceID, preparationID: record.PreparationID, processKey: ProcessKey(record),
	}
	attempt.provider, _ = adapter.(PreparationReleaser)
	if native, ok := adapter.(interface{ NativeRegistry() *AgentRegistry }); ok {
		attempt.registry = native.NativeRegistry()
	}
	ctx = context.WithValue(ctx, preparationKey{}, attempt)
	defer func() {
		if resultErr != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := attempt.release(cleanup); err != nil {
				resultErr = errors.Join(resultErr, err)
			}
		}
	}()
	for index := range record.Steps {
		step := record.Steps[index].Kind
		// Providers with no release hook handle cancellation at step entry.
		// In particular, Android uses the record to undo pre-launch settings
		// and scripts before ownership passes to its launcher exit observer.
		if attempt.provider != nil && ctx.Err() != nil {
			return Prepared{}, nil, ctx.Err()
		}
		if progress != nil {
			progress(step, false, nil)
		}
		result, err := adapter.ExecutePreparation(ctx, record, index)
		for key, value := range result.Binding {
			record.Bindings[key] = value
		}
		if result.Device.DeviceID != "" {
			record.CandidateDevice = result.Device
			launcherExit = result.LauncherExit
		}
		if err == nil && index == len(record.Steps)-1 {
			err = ctx.Err()
			if err == nil && attempt.agent != nil {
				attempt.agent.preparation = attempt
				err = attempt.registry.bind(ctx, record.CandidateDevice, attempt.agent)
			}
		}
		if progress != nil {
			progress(step, true, err)
		}
		if err != nil {
			return Prepared{}, nil, err
		}
	}
	prepared = Prepared{Device: record.CandidateDevice}
	prepared.Device.DeviceID = device.DeviceID
	prepared.Device.PreparationID = record.PreparationID
	if directories != nil {
		directories.CompletePreparation(device.DeviceID, record.PreparationID)
	}
	return prepared, launcherExit, nil
}
