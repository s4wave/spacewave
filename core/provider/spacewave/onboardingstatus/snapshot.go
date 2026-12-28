package onboardingstatus

import (
	provider "github.com/s4wave/spacewave/core/provider"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
)

// Snapshot carries Provider Account state needed by the route-status projection.
type Snapshot struct {
	// AccountStatus is the account's current status.
	AccountStatus provider.ProviderAccountStatus
	// SubscriptionStatus is the account's billing status.
	SubscriptionStatus s4wave_provider_spacewave.BillingStatus
	// CancelAt is when the subscription cancels, in unix milliseconds.
	CancelAt int64
	// DeleteAt is when the account is deleted, in unix milliseconds.
	DeleteAt int64
	// LifecycleUpdatedAt is when the account lifecycle last changed, in unix milliseconds.
	LifecycleUpdatedAt int64
	// DeletedAt is when the account was deleted, in unix milliseconds.
	DeletedAt int64
	// EmailVerified reports whether the account verified its email.
	EmailVerified bool
	// LifecycleState is the account's lifecycle state.
	LifecycleState s4wave_provider_spacewave.AccountLifecycleState
	// SelfEnrollmentSummary is the cached self-enrollment gate state.
	SelfEnrollmentSummary SelfEnrollmentSummary
	// SelfEnrollmentRejoinActive reports whether a self-enrollment rejoin is running.
	SelfEnrollmentRejoinActive bool
	// CheckoutInProgress reports whether a billing checkout is in progress.
	CheckoutInProgress bool
	// ManagedBillingSummary holds the managed billing account counts.
	ManagedBillingSummary ManagedBillingSummary
}
