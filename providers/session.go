package providers

import (
	"errors"

	"github.com/vilox-io/vilox-device/contracts"
)

// Hardware identity comes from the platform carrier. Hello binds that carrier
// to the native protocol. A new preparation or session/open can replace
// the previous session, while a control probe must retain its identity.
func ValidateHello(hello contracts.NativeHello, device contracts.Device) error {
	if hello.ProtocolVersion != contracts.NativeProtocolVersion {
		return errors.New("NATIVE_PROTOCOL_VERSION_MISMATCH")
	}
	if hello.DeviceID != device.DeviceID || hello.Platform != device.Platform || hello.Session.SessionID == "" {
		return errors.New("NATIVE_HELLO_INVALID")
	}
	return nil
}
