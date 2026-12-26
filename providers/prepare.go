package providers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/vilox-io/vilox-device/contracts"
)

// Prepare plans and executes a device's recorded preparation steps and
// assembles the execution connection the Engine keeps in this process.
// progress reports each step twice: once as it starts and once when it
// completes, with any step error attached to the completion report.
func Prepare(ctx context.Context, adapter Provider, device contracts.Device, input Preparation, progress func(string, bool, error)) (Prepared, LauncherExit, error) {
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
	var launcherExit LauncherExit
	for index := range record.Steps {
		step := record.Steps[index].Kind
		if progress != nil {
			progress(step, false, nil)
		}
		result, err := adapter.ExecutePreparation(ctx, record, index)
		if err != nil {
			if progress != nil {
				progress(step, true, err)
			}
			return Prepared{}, nil, err
		}
		if progress != nil {
			progress(step, true, nil)
		}
		if result.Device.DeviceID != "" {
			record.CandidateDevice = result.Device
			launcherExit = result.LauncherExit
		}
		for key, value := range result.Binding {
			record.Bindings[key] = value
		}
	}
	prepared := Prepared{Device: record.CandidateDevice}
	prepared.Device.DeviceID = device.DeviceID
	prepared.Device.PreparationID = record.PreparationID
	if directories != nil {
		directories.CompletePreparation(device.DeviceID, record.PreparationID)
	}
	return prepared, launcherExit, nil
}
