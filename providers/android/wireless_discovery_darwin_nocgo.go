//go:build darwin && !cgo

package android

import (
	"context"
	"errors"
	"github.com/vilox-io/vilox-device/contracts"
)

func (p *Provider) discoverWirelessServices(context.Context) ([]contracts.WirelessCandidate, error) {
	return nil, errors.New("ANDROID_BONJOUR_REQUIRES_CGO")
}
