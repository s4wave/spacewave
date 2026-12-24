package clouderror

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	cbackoff "github.com/aperturerobotics/util/backoff/cbackoff"
	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
)

// Error is a structured error from the Spacewave cloud API.
type Error struct {
	// StatusCode is the HTTP status code.
	StatusCode int
	// Code is the error code from the cloud.
	Code string
	// Message is the human-readable error message.
	Message string
	// Retryable indicates whether the client should retry.
	Retryable bool
	// RetryAfterSeconds is the suggested retry delay.
	RetryAfterSeconds uint32
}

// Error returns a string representation of the cloud error.
func (e *Error) Error() string {
	msg := strconv.Itoa(e.StatusCode) + " " + e.Code + ": " + e.Message
	if e.RetryAfterSeconds > 0 {
		msg += " [retry_after=" + strconv.FormatUint(uint64(e.RetryAfterSeconds), 10) + "]"
	}
	return msg
}

// Is reports a blocked code as sobject.ErrResourceBlocked, so consumers that
// cannot import this package still decide on the block by type.
func (e *Error) Is(target error) bool {
	return target == sobject.ErrResourceBlocked && blockedCodes[e.Code]
}

// unauthCodes are error codes indicating the session key is stale but the
// account still exists. These are recoverable via reauthentication.
var unauthCodes = map[string]bool{
	"unknown_session":   true,
	"invalid_signature": true,
	"unknown_keypair":   true,
}

// deletedCodes are error codes indicating the account itself is gone.
// These are permanent and trigger the account deletion cascade.
var deletedCodes = map[string]bool{
	"account_not_found": true,
	"invalid_peer_id":   true,
	"unknown_entity":    true,
}

// blockedCodes are error codes indicating a resource is blocked (e.g. DMCA
// takedown). These are permanent until manually retried by the user.
var blockedCodes = map[string]bool{
	"dmca_blocked": true,
}

// PackReplacementConflictCode rejects a pack replacement or trash request
// whose packs are missing, superseded, claimed by another replacement, or not
// in the state the request expects. Retrying the
// same replacement cannot succeed. The client must pull and plan again.
const PackReplacementConflictCode = "pack_replacement_conflict"

// StaleRecoveryEnvelopesCode is the 409 error code of a seeded create whose
// recovery envelopes do not cover the account's current keypairs. The keypairs
// changed after the client sealed them, so the client reads the keypairs again,
// seals again and retries.
const StaleRecoveryEnvelopesCode = "stale_recovery_envelopes"

// permanentCodes is the union of unauthCodes, deletedCodes, blockedCodes, and
// the pack replacement conflict.
var permanentCodes = func() map[string]bool {
	// Build the permanentCodes map from every permanent code set.
	m := make(map[string]bool, len(unauthCodes)+len(deletedCodes)+len(blockedCodes)+1)
	for k := range unauthCodes {
		m[k] = true
	}
	for k := range deletedCodes {
		m[k] = true
	}
	for k := range blockedCodes {
		m[k] = true
	}
	m[PackReplacementConflictCode] = true
	return m
}()

// Parse parses a cloud API error response body into an Error. A body that is
// not a cloud error, such as a gateway's 502 during a deploy, is retryable when
// its status is a server error or 429.
func Parse(statusCode int, body []byte) *Error {
	// Unmarshal the api.ErrorResponse body.
	ce := &Error{StatusCode: statusCode}
	var resp api.ErrorResponse
	if err := resp.UnmarshalJSON(body); err == nil {
		ce.Code = resp.GetCode()
		ce.Message = resp.GetMessage()
		ce.Retryable = resp.GetRetryable()
		ce.RetryAfterSeconds = resp.GetRetryAfterSeconds()
	}

	// Judge a response without a cloud error code by its status, and never
	// retry a permanent code.
	if ce.Code == "" {
		ce.Retryable = statusCode >= http.StatusInternalServerError || statusCode == http.StatusTooManyRequests
	}
	if permanentCodes[ce.Code] {
		ce.Retryable = false
	}
	return ce
}

// ParseResponse parses a cloud API error response and retry hints.
func ParseResponse(resp *http.Response, body []byte) *Error {
	// Parse the body error and apply the Retry-After header delay when it is longer.
	ce := Parse(resp.StatusCode, body)
	headerDelay := ParseRetryAfterHeader(resp.Header.Get("Retry-After"), time.Now())
	if headerDelay <= 0 {
		return ce
	}
	headerSeconds := retryAfterSeconds(headerDelay)
	if headerSeconds > ce.RetryAfterSeconds {
		ce.RetryAfterSeconds = headerSeconds
	}
	return ce
}

func retryAfterSeconds(delay time.Duration) uint32 {
	seconds := delay / time.Second
	if seconds >= time.Duration(math.MaxUint32) {
		return math.MaxUint32
	}
	if delay%time.Second != 0 {
		seconds++
	}
	return uint32(seconds) //nolint:gosec // the MaxUint32 duration bound above protects the API field.
}

// ParseRetryAfterHeader parses a Retry-After header as delay seconds or date.
func ParseRetryAfterHeader(header string, now time.Time) time.Duration {
	// Trim the header and parse it as a seconds value or an HTTP date.
	header = strings.TrimSpace(header)
	if header == "" {
		return 0
	}
	seconds, err := strconv.ParseUint(header, 10, 32)
	if err == nil {
		return time.Duration(seconds) * time.Second
	}
	at, err := http.ParseTime(header)
	if err != nil {
		return 0
	}
	if !at.After(now) {
		return 0
	}
	return at.Sub(now)
}

// IsNonRetryable checks if an error is a non-retryable cloud error.
func IsNonRetryable(err error) bool {
	var ce *Error
	if errors.As(err, &ce) {
		return !ce.Retryable
	}
	return false
}

// IsUnauth checks if an error indicates a stale session key.
func IsUnauth(err error) bool {
	var ce *Error
	if errors.As(err, &ce) {
		return unauthCodes[ce.Code]
	}
	return false
}

// IsAccountDeleted checks if an error indicates the account is gone.
func IsAccountDeleted(err error) bool {
	var ce *Error
	if errors.As(err, &ce) {
		return deletedCodes[ce.Code]
	}
	return false
}

// IsBlocked checks if an error indicates a manually retryable block.
func IsBlocked(err error) bool {
	var ce *Error
	if errors.As(err, &ce) {
		return blockedCodes[ce.Code]
	}
	return false
}

// IsPackReplacementConflict checks if an error rejects a stale pack
// replacement.
func IsPackReplacementConflict(err error) bool {
	var ce *Error
	return errors.As(err, &ce) && ce.Code == PackReplacementConflictCode
}

// IsStaleRecoveryEnvelopes checks if an error is the 409 that rejects a seeded
// create sealed to keypairs the account no longer holds. It is not a
// conflict over the created resource, and it is not the 400
// invalid_recovery_envelopes, which no retry can fix.
func IsStaleRecoveryEnvelopes(err error) bool {
	var ce *Error
	return errors.As(err, &ce) && ce.StatusCode == http.StatusConflict && ce.Code == StaleRecoveryEnvelopesCode
}

// IsAccessGated checks if a cloud error should wait for access-state
// invalidation instead of retrying.
func IsAccessGated(err error) bool {
	var ce *Error
	if !errors.As(err, &ce) {
		return false
	}
	switch ce.Code {
	case "account_not_found",
		"account_read_only",
		"dmca_blocked",
		"insufficient_role",
		"rbac_denied",
		"resource_not_found",
		"subscription_readonly",
		"subscription_required":
		return true
	}
	return false
}

// IsWriteGated checks if a cloud error refuses a write because the account may
// not write now, as when it is read-only or its subscription lapsed, rather
// than because the caller lacks the authority to make it.
func IsWriteGated(err error) bool {
	var ce *Error
	if !errors.As(err, &ce) || ce.StatusCode != http.StatusForbidden {
		return false
	}
	switch ce.Code {
	case "account_read_only",
		"subscription_readonly",
		"subscription_required":
		return true
	}
	return false
}

// IsLimitReached checks if a cloud error refuses an upload because the
// account reached its storage or spending limit. The upload waits until the
// account state changes, as when the limit is raised, instead of retrying.
func IsLimitReached(err error) bool {
	var ce *Error
	if !errors.As(err, &ce) {
		return false
	}
	return ce.Code == "storage_limit" || ce.Code == "spending_limit"
}

// IsNotFound checks if an error says that the cloud does not have the resource.
// A 404 without that code, as from a gateway, says nothing about it.
func IsNotFound(err error) bool {
	var ce *Error
	return errors.As(err, &ce) && ce.StatusCode == http.StatusNotFound && ce.Code == "not_found"
}

// IsStatus returns true when err is a cloud error with the given HTTP status.
func IsStatus(err error, statusCode int) bool {
	var ce *Error
	return errors.As(err, &ce) && ce.StatusCode == statusCode
}

// RetryAfter returns the server-provided retry delay, if any.
func RetryAfter(err error) time.Duration {
	var ce *Error
	if !errors.As(err, &ce) || ce.RetryAfterSeconds == 0 {
		return 0
	}
	return time.Duration(ce.RetryAfterSeconds) * time.Second
}

// RetryDelay prefers the server-provided retry delay when it is longer than the
// local fallback backoff.
func RetryDelay(err error, fallback time.Duration) time.Duration {
	retryAfter := RetryAfter(err)
	if retryAfter > 0 && (fallback == cbackoff.Stop || retryAfter > fallback) {
		return retryAfter
	}
	return fallback
}
