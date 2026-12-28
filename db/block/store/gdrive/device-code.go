package block_store_gdrive

import "time"

// DeviceCode is a device sign-in waiting for the user's approval.
type DeviceCode struct {
	// UserCode is the code the user enters at VerificationURL.
	UserCode string
	// VerificationURL is the page where the user enters UserCode.
	VerificationURL string
	// Interval is the least time between two polls.
	Interval time.Duration
	// Expiry is when the codes expire, zero when unknown.
	Expiry time.Time
	// deviceCode is the code the polls exchange.
	deviceCode string
}
