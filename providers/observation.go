package providers

import (
	"bytes"
	"errors"
	"image/png"

	"github.com/vilox-io/vilox-device/contracts"
)

// Validate against the actual request before any consumer can publish a
// frame. The batch separately checks that it still owns this session.
func validateObservationReply(frame RawObservation, request contracts.NativeObservationRequest) error {
	if frame.Projection != request.Projection {
		return errors.New("NATIVE_OBSERVATION_PROJECTION_MISMATCH")
	}
	if err := ValidateObservation(frame, contracts.Device{SessionID: request.SessionID}); err != nil {
		return err
	}
	if contracts.ObservationHasPixels(frame.Projection) {
		// DecodeConfig alone accepts a truncated image ending after IHDR.
		if _, err := png.Decode(bytes.NewReader(frame.Screenshot)); err != nil {
			return errors.New("NATIVE_SCREENSHOT_INVALID")
		}
	}
	return nil
}

// ValidateObservation checks that a native read contains the requested
// projection for this execution session. It does not compare repeated reads or
// require the whole screen to match any other capture.
func ValidateObservation(o RawObservation, d contracts.Device) error {
	if o.Projection != contracts.ObserveTree && o.Projection != contracts.ObservePixels && o.Projection != contracts.ObserveCombined {
		return errors.New("NATIVE_OBSERVATION_PROJECTION_INVALID")
	}
	if o.SessionID == "" || o.SessionID != d.SessionID {
		return errors.New("NATIVE_OBSERVATION_IDENTITY_MISMATCH")
	}
	if contracts.ObservationHasPixels(o.Projection) {
		if len(o.Screenshot) == 0 || len(o.Screenshot) > 32<<20 {
			return errors.New("NATIVE_SCREENSHOT_BUDGET")
		}
		config, err := png.DecodeConfig(bytes.NewReader(o.Screenshot))
		// Bound allocation before decoding a native physical-pixel frame.
		// Native coordinates run from 0 through 8191 on each axis.
		if err != nil || config.Width < 1 || config.Height < 1 || config.Width > 8192 || config.Height > 8192 {
			return errors.New("NATIVE_SCREENSHOT_INVALID")
		}
	} else if len(o.Screenshot) != 0 {
		return errors.New("NATIVE_UNREQUESTED_PIXELS")
	}
	if contracts.ObservationHasTree(o.Projection) {
		if o.TreeStructure != "hierarchical" && o.TreeStructure != "flat" {
			return errors.New("NATIVE_TREE_STRUCTURE_INVALID")
		}
	} else if len(o.Tree) != 0 || o.TreeStructure != "" || o.TreeComplete != nil || o.KeyboardVisible != nil {
		return errors.New("NATIVE_UNREQUESTED_TREE")
	}
	return nil
}
