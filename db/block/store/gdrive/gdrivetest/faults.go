package gdrivetest

import "net/http"

// RateLimitFault is a 403 rateLimitExceeded answer, which a client retries.
func RateLimitFault() Fault {
	return Fault{Status: http.StatusForbidden, Reason: "rateLimitExceeded", Message: "Rate Limit Exceeded"}
}

// UserRateLimitFault is a 403 userRateLimitExceeded answer for a burst of
// calls, which a client retries.
func UserRateLimitFault() Fault {
	return Fault{
		Status:  http.StatusForbidden,
		Reason:  "userRateLimitExceeded",
		Message: "User Rate Limit Exceeded. Rate of requests for user exceed configured project quota.",
	}
}

// TooManyRequestsFault is a 429 answer.
func TooManyRequestsFault() Fault {
	return Fault{Status: http.StatusTooManyRequests, Reason: "rateLimitExceeded", Message: "Too Many Requests"}
}

// ServerErrorFault is a 503 backendError answer.
func ServerErrorFault() Fault {
	return Fault{Status: http.StatusServiceUnavailable, Reason: "backendError", Message: "Backend Error"}
}

// UploadLimitFault is the answer to an upload past the daily upload limit.
func UploadLimitFault() Fault {
	return Fault{Status: http.StatusForbidden, Reason: "userRateLimitExceeded", Message: "User rate limit exceeded."}
}

// QuotaFullFault is the answer to an upload into a full Drive.
func QuotaFullFault() Fault {
	return Fault{Status: http.StatusForbidden, Reason: "storageQuotaExceeded", Message: "The user's Drive storage quota has been exceeded."}
}

// SessionGoneFault is a 404 on a resumable session URI, which also ends the
// session.
func SessionGoneFault() Fault {
	return Fault{Status: http.StatusNotFound, Reason: "notFound", Message: "Upload session not found."}
}

// DropFault closes the connection after n bytes of the request body.
func DropFault(n int) Fault {
	return Fault{Drop: true, DropAfter: n}
}

// LostReplyFault serves the call and then closes the connection before the
// reply.
func LostReplyFault() Fault {
	return Fault{Drop: true, AfterCommit: true}
}
