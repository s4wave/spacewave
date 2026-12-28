package provider_spacewave

// ConfirmDeleteNowCodeResult is the parsed response from delete-now confirmation.
type ConfirmDeleteNowCodeResult struct {
	// DeleteAt is when the pending-delete countdown ends.
	DeleteAt uint64
	// InvoiceTotal is Stripe's final invoice total in cents.
	InvoiceTotal int64
	// InvoiceAmountDue is the final invoice amount due in cents.
	InvoiceAmountDue int64
	// InvoiceCurrency is the final invoice currency code.
	InvoiceCurrency string
	// InvoiceStatus is the final invoice status.
	InvoiceStatus string
	// ChargeAttempted reports whether Stripe attempted an immediate charge.
	ChargeAttempted bool
	// RefundAmount is the immediate refund amount in cents.
	RefundAmount int64
	// RefundCurrency is the refund currency code.
	RefundCurrency string
}
