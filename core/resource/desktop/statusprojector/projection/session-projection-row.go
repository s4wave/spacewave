package projection

import (
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/provider/spacewave/selfenrollmentprojection"
	"github.com/s4wave/spacewave/core/session"
)

// SessionProjectionRow carries one Session row snapshot into
// BuildSessionProjection.
type SessionProjectionRow struct {
	// Entry is the Session list entry.
	Entry *session.SessionListEntry
	// Metadata holds the Session metadata.
	Metadata *session.SessionMetadata
	// AccountStatus is the status of the owning provider account.
	AccountStatus provider.ProviderAccountStatus
	// SelfEnrollment holds the self-enrollment projection for the account.
	SelfEnrollment *selfenrollmentprojection.Projection
}
