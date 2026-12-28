package web_view_handler

import "github.com/aperturerobotics/util/filter"

// WebViewHandlersWithFilters wraps multiple handlers with both global and per-handler filters.
type WebViewHandlersWithFilters struct {
	// Handlers is the list of handlers with their individual filters.
	Handlers []WebViewHandlerWithFilters
	// GlobalWebViewIdFilter filters by web view id (applies to all handlers).
	GlobalWebViewIdFilter *filter.StringFilter
	// GlobalWebViewParentIdFilter filters by web view parent id (applies to all handlers).
	GlobalWebViewParentIdFilter *filter.StringFilter
}
