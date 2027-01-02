package os_skiff_wifiaware

import "github.com/pkg/errors"

var (
	// ErrBootstrapDisabled is returned when CLI arguments are requested while
	// opt-in Wi-Fi Aware bootstrap is disabled.
	ErrBootstrapDisabled = errors.New("skiff wifiaware bootstrap: opt-in bootstrap is disabled")
	// ErrUnattendedBootstrapUnsupported is returned when unattended signed
	// bootstrap is requested before Spacewave OS's signed pre-enrollment
	// contract exists.
	ErrUnattendedBootstrapUnsupported = errors.New(
		"skiff wifiaware bootstrap: unattended signed bootstrap is out of scope until Spacewave OS signed pre-enrollment exists",
	)
	// ErrInvalidBootstrapMode is returned when an unrecognized bootstrap mode is configured.
	ErrInvalidBootstrapMode = errors.New("skiff wifiaware bootstrap: unsupported bootstrap mode")
	// ErrBootstrapTimeoutOutOfRange is returned when the beacon timeout is not
	// within [1s, wifiaware.PairingBeaconTimeout].
	ErrBootstrapTimeoutOutOfRange = errors.New("skiff wifiaware bootstrap: timeout must be between 1s and 10m")
)
