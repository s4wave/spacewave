package block_store_gdrive

import (
	"strconv"
	"time"

	"github.com/pkg/errors"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
)

var (
	// ErrUploadLimit is returned when Drive refuses an upload past the
	// account's daily upload limit. It is not retried.
	ErrUploadLimit = errors.New("google drive daily upload limit reached")
	// ErrQuotaFull is returned when the Drive storage quota is full. It is
	// not retried.
	ErrQuotaFull = errors.New("google drive storage quota is full")
	// ErrDeleteRefused is returned by DeleteObject: backups never delete.
	ErrDeleteRefused = errors.New("google drive backups never delete objects")
	// ErrChecksumMismatch is returned when the MD5 Drive computed of an
	// upload differs from the MD5 of the data sent. The upload is retried.
	ErrChecksumMismatch = errors.New("google drive checksum differs from the uploaded data")
)

// errSessionGone marks a resumable session the server no longer knows, which
// restarts the upload from byte 0.
var errSessionGone = errors.New("google drive upload session is gone")

// rateReasons are the 403 reasons of a rate limit, which are retried.
var rateReasons = map[string]bool{
	"rateLimitExceeded":     true,
	"userRateLimitExceeded": true,
}

// uploadLimitMessage is the message of a 403 userRateLimitExceeded on an
// upload past the daily upload limit.
const uploadLimitMessage = "User rate limit exceeded."

// apiError is a Drive answer with an error status.
type apiError struct {
	// status is the HTTP status.
	status int
	// reason and message are the first error item of the body.
	reason, message string
	// retryAfter is the wait the server asked for, if any.
	retryAfter time.Duration
	// kind is the sentinel the answer matches: ErrNotFound, ErrUploadLimit
	// or ErrQuotaFull, or nil.
	kind error
	// staleToken marks a 401 whose access token the client dropped, which a
	// retry sends with a refreshed one.
	staleToken bool
}

// Error describes the answer.
func (e *apiError) Error() string {
	msg := "google drive: http " + strconv.Itoa(e.status)
	if e.reason != "" {
		msg += " " + e.reason
	}
	if e.message != "" {
		msg += ": " + e.message
	}
	return msg
}

// Unwrap returns the sentinel the answer matches.
func (e *apiError) Unwrap() error {
	return e.kind
}

// transportError is a request that got no complete answer: the connection
// failed or the body broke off. Its effect on the server is unknown.
type transportError struct {
	err error
}

// Error describes the failure.
func (e *transportError) Error() string {
	return "google drive transport: " + e.err.Error()
}

// Unwrap returns the underlying error.
func (e *transportError) Unwrap() error {
	return e.err
}

// classify builds the error of an answer with an error status.
func classify(status int, reason, message string, upload bool) *apiError {
	// Keep the answer's details.
	e := &apiError{status: status, reason: reason, message: message}

	// Mark the answers callers match: a missing file, the daily upload limit
	// and a full quota.
	switch {
	case status == 404:
		e.kind = block_store_s3.ErrNotFound
	case status == 403 && upload && reason == "userRateLimitExceeded" && message == uploadLimitMessage:
		e.kind = ErrUploadLimit
	case status == 403 && (reason == "storageQuotaExceeded" || reason == "quotaExceeded"):
		e.kind = ErrQuotaFull
	}
	return e
}

// effectUnknown reports whether a call that failed with err may have taken
// effect: no answer came back, or the server failed while serving it.
func effectUnknown(err error) bool {
	var te *transportError
	var ae *apiError
	return errors.As(err, &te) || (errors.As(err, &ae) && ae.status >= 500)
}

// retryable reports whether an operation that failed with err may succeed
// when tried again.
func retryable(err error) bool {
	// A lost connection, a gone session and a bad checksum are retried.
	var te *transportError
	if errors.As(err, &te) || errors.Is(err, errSessionGone) || errors.Is(err, ErrChecksumMismatch) {
		return true
	}

	// Retry rate limits and server errors, but no answer a sentinel marks.
	var ae *apiError
	if !errors.As(err, &ae) || ae.kind != nil {
		return false
	}
	switch {
	case ae.staleToken, ae.status == 429, ae.status == 408, ae.status >= 500:
		return true
	case ae.status == 403:
		return rateReasons[ae.reason]
	}
	return false
}
