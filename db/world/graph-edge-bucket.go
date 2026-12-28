package world

// GraphEdgeBucket contains grouped graph edges for one origin object key.
type GraphEdgeBucket struct {
	// OriginObjectKey is the requested origin object key.
	OriginObjectKey string
	// Outgoing contains quads where the origin is the subject.
	Outgoing []GraphQuad
	// Incoming contains quads where the origin is the object.
	Incoming []GraphQuad
	// OutgoingTruncated indicates more outgoing edges matched than were returned.
	OutgoingTruncated bool
	// IncomingTruncated indicates more incoming edges matched than were returned.
	IncomingTruncated bool
	// CreationOrder reports that each direction's edges come in the order
	// their endpoint objects were created, oldest first or newest first when
	// the query is Reverse. Otherwise they come in endpoint key text order, and
	// a reader that needs creation order must read every page.
	CreationOrder bool
}
