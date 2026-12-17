package s4wave_space

import (
	"errors"
	"net/url"
	"path"
	"strconv"
	"strings"
)

// CrossSpaceURIScheme is the URI scheme for Device-portable cross-Space links.
const CrossSpaceURIScheme = "space://"

// ErrEmptyCrossSpaceID is returned when a space:// URI omits its Space ID.
var ErrEmptyCrossSpaceID = errors.New("cross-space URI requires a space ID")

// SubpathDelimiter is the delimiter between segments in a spacewave URI.
const SubpathDelimiter = "/-/"

// PathSeparator is the path separator.
const PathSeparator = "/"

// SpacewaveURI is a parsed spacewave URI.
//
// Full form: /u/{session_idx}/so/{space_id}/-/{objectKey}/-/{path}/-/{nested}.
// Cross-Space form: space://{space_id}/-/{objectKey}/-/{path}/-/{nested}, with
// SessionIdx 0.
// Short form: objectKey/-/path, with session 1 and no Space.
type SpacewaveURI struct {
	// SessionIdx is the session index.
	SessionIdx uint32
	// SpaceID is the space identifier.
	SpaceID string
	// Segments contains the decoded path segments split by /-/ delimiters:
	// [0] is the object key, [1] the path and [2:] the nested paths.
	Segments []string
}

// ParseSpacewaveURI parses a spacewave URI string.
//
// When the argument starts with /u/, the full form is parsed:
//
//	/u/{session_idx}/so/{space_id}/-/{objectKey}/-/{path}/-/{nested}
//
// When the argument contains /-/ without a /u/ prefix, defaults are applied
// (session=1, space="") and the string is split on /-/ delimiters.
//
// A plain string without /-/ is treated as an object key only.
//
// This is the one reader of a Spacewave address, whose writer is
// escapeObjectKey in object-uri.ts: the address is cleaned, split on /-/, and
// then the Space ID and each segment are percent-decoded, so an escape carries
// what the structure would otherwise consume: "%2F" is a slash beside an empty
// segment, "%2E" a dot of a "." or ".." segment, and "%2D" a "-" segment. A
// part that is not valid percent-encoding, such as a raw "100%", is taken as
// written, as the web router takes a hash path it cannot decode.
func ParseSpacewaveURI(uri string) (SpacewaveURI, error) {
	// Parse Device-portable space:// URIs before path.Clean collapses //.
	var result SpacewaveURI
	var err error
	if after, ok := strings.CutPrefix(uri, CrossSpaceURIScheme); ok {
		result, err = parseCrossSpaceURI(after)
		if err != nil {
			return SpacewaveURI{}, err
		}
	} else {
		// Normalize the Spacewave URI before interpreting its session prefix.
		cleaned := path.Clean("/" + uri)
		uri = strings.TrimPrefix(cleaned, "/")

		// Parse session-qualified Spacewave URIs through the full URI parser, and
		// unqualified segments under the default session.
		if strings.HasPrefix(uri, "u/") {
			result, err = parseFullURI(uri)
			if err != nil {
				return SpacewaveURI{}, err
			}
		} else {
			result = SpacewaveURI{SessionIdx: 1, Segments: splitSegments(uri)}
		}
	}

	// Decode the escapes the structure left in place.
	result.SpaceID = UnescapeURIPart(result.SpaceID)
	for i, seg := range result.Segments {
		result.Segments[i] = UnescapeURIPart(seg)
	}
	return result, nil
}

// parseCrossSpaceURI parses the remainder after space:// into a SpacewaveURI
// with SessionIdx 0.
func parseCrossSpaceURI(rest string) (SpacewaveURI, error) {
	// Clean relative steps while preserving percent-escaped structural bytes.
	cleaned := path.Clean("/" + rest)
	rest = strings.TrimPrefix(cleaned, "/")
	if rest == "" || rest == "-" {
		return SpacewaveURI{}, ErrEmptyCrossSpaceID
	}

	// Split the Space ID up to the first /-/ delimiter, matching /u/.../so/.
	result := SpacewaveURI{SessionIdx: 0}
	delimIdx := strings.Index(rest, SubpathDelimiter)
	if delimIdx == -1 {
		rest = strings.TrimSuffix(rest, "/-")
		if rest == "" || rest == "-" {
			return SpacewaveURI{}, ErrEmptyCrossSpaceID
		}
		result.SpaceID = rest
		return result, nil
	}
	result.SpaceID = rest[:delimIdx]
	if result.SpaceID == "" || result.SpaceID == "-" {
		return SpacewaveURI{}, ErrEmptyCrossSpaceID
	}
	tail := rest[delimIdx+len(SubpathDelimiter):]
	if tail != "" {
		result.Segments = splitSegments(tail)
	}
	return result, nil
}

// EscapeObjectKey escapes an object key or Space ID for a spacewave URI,
// matching escapeObjectKey in object-uri.ts so ParseSpacewaveURI reads it back
// identically.
func EscapeObjectKey(objectKey string) string {
	// Encode each segment and escape slashes adjacent to empty segments.
	segments := strings.Split(objectKey, PathSeparator)
	var b strings.Builder
	b.WriteString(escapeKeySegment(segments[0]))
	for i := 1; i < len(segments); i++ {
		if segments[i-1] != "" && segments[i] != "" {
			b.WriteString(PathSeparator)
		} else {
			b.WriteString("%2F")
		}
		b.WriteString(escapeKeySegment(segments[i]))
	}
	return b.String()
}

// escapeKeySegment percent-encodes one key segment, escaping whole ".", "..",
// and "-" segments that url.PathEscape would leave raw.
func escapeKeySegment(segment string) string {
	switch segment {
	case ".":
		return "%2E"
	case "..":
		return "%2E%2E"
	case "-":
		return "%2D"
	default:
		return url.PathEscape(segment)
	}
}

// FormatCrossSpaceURI formats ref as a Device-portable space:// URI.
// Returns an empty string when ref is nil or lacks a SpaceId.
func FormatCrossSpaceURI(ref *CrossSpaceRef) string {
	// Reject empty references and format escaped Space ID, key, and subpath.
	if ref == nil || ref.GetSpaceId() == "" {
		return ""
	}
	out := CrossSpaceURIScheme + EscapeObjectKey(ref.GetSpaceId())
	if ref.GetObjectKey() == "" {
		return out
	}
	out += SubpathDelimiter + EscapeObjectKey(ref.GetObjectKey())
	if ref.GetSubpath() != "" {
		out += SubpathDelimiter + EscapeObjectKey(ref.GetSubpath())
	}
	return out
}

// ParseCrossSpaceURI parses a space:// URI into a CrossSpaceRef.
func ParseCrossSpaceURI(uri string) (*CrossSpaceRef, error) {
	// Enforce the space:// scheme and populate CrossSpaceRef fields.
	if !strings.HasPrefix(uri, CrossSpaceURIScheme) {
		return nil, errors.New("URI must start with space://")
	}
	parsed, err := ParseSpacewaveURI(uri)
	if err != nil {
		return nil, err
	}
	ref := &CrossSpaceRef{SpaceId: parsed.SpaceID}
	if len(parsed.Segments) > 0 {
		ref.ObjectKey = parsed.Segments[0]
	}
	if len(parsed.Segments) > 1 {
		ref.Subpath = strings.Join(parsed.Segments[1:], SubpathDelimiter)
	}
	return ref, nil
}

// UnescapeURIPart percent-decodes one part of a Spacewave address, such as a
// Space ID or a segment, or returns it as written when it is not valid
// percent-encoding. Every reader of the address decodes through it.
func UnescapeURIPart(part string) string {
	if dec, err := url.PathUnescape(part); err == nil {
		return dec
	}
	return part
}

// parseFullURI parses the full /u/{idx}/so/{space_id}/... form.
func parseFullURI(uri string) (SpacewaveURI, error) {
	// uri starts with "u/"
	rest := strings.TrimPrefix(uri, "u/")

	// extract session index
	idx, rest := splitFirst(rest, "/")
	sessIdx, err := strconv.ParseUint(idx, 10, 32)
	if err != nil {
		return SpacewaveURI{}, err
	}
	result := SpacewaveURI{SessionIdx: uint32(sessIdx)}

	// Return the parsed session when the URI has no remaining segments.
	if rest == "" {
		return result, nil
	}

	// check for "so/" prefix for space ID
	if after, ok := strings.CutPrefix(rest, "so/"); ok {
		rest = after
		// space ID is everything up to the first /-/ or end of string
		delimIdx := strings.Index(rest, SubpathDelimiter)
		if delimIdx == -1 {
			result.SpaceID = rest
			return result, nil
		}
		result.SpaceID = rest[:delimIdx]
		rest = rest[delimIdx+len(SubpathDelimiter):]
	}

	// Parse object and nested path segments after the Spacewave session and space.
	if rest != "" {
		result.Segments = splitSegments(rest)
	}

	return result, nil
}

// splitSegments splits a URI remainder on /-/ delimiters into segments.
// Trailing "/-" markers are cleaned.
func splitSegments(s string) []string {
	// strip trailing "/-" marker
	s = strings.TrimSuffix(s, "/-")

	// Preserve an empty URI remainder as an absent segment list.
	if s == "" {
		return nil
	}

	// Collect URI segments while discarding empty trailing delimiter markers.
	parts := strings.Split(s, SubpathDelimiter)
	result := make([]string, 0, len(parts))
	for _, p := range parts {
		// clean trailing "-" markers from individual segments
		if p == "-" {
			continue
		}
		p = strings.TrimSuffix(p, "/-")
		result = append(result, p)
	}
	return result
}

// splitFirst splits s on the first occurrence of sep.
// Returns (s, "") if sep is not found.
func splitFirst(s, sep string) (string, string) {
	before, after, ok := strings.Cut(s, sep)
	if !ok {
		return s, ""
	}
	return before, after
}

// ObjectURI is a parsed object URI containing an object key and subpath.
type ObjectURI struct {
	// ObjectKey is the object key portion of the URI.
	ObjectKey string
	// Path is the subpath portion of the URI.
	Path string
}

// ParseObjectURI parses a URI path to extract object key and subpath components.
// Uses /-/ as delimiter between object key and subpath.
// A trailing /- is treated the same as /-/ with empty path.
func ParseObjectURI(uri string) ObjectURI {
	// Normalize the object URI before interpreting its subpath delimiter.
	cleaned := path.Clean("/" + uri)
	uri = strings.TrimPrefix(cleaned, "/")

	// A bare delimiter marker is the subpath delimiter with no key and no path.
	if uri == "-" {
		return ObjectURI{}
	}

	// if URI starts with subpath delimiter, remove it
	trimmed := strings.TrimPrefix(SubpathDelimiter, "/")
	uri = strings.TrimPrefix(uri, trimmed)

	// Separate the object key from its subpath and normalize the trailing marker.
	delimIdx := strings.Index(uri, SubpathDelimiter)
	if delimIdx != -1 {
		objectKey := uri[:delimIdx]
		p := uri[delimIdx+len(SubpathDelimiter):]
		if p == "-" {
			p = ""
		} else {
			p = strings.TrimSuffix(p, "/-")
		}
		return ObjectURI{ObjectKey: objectKey, Path: p}
	}

	// Parse an object key without a subpath delimiter.
	uri = strings.TrimSuffix(uri, "/-")
	return ObjectURI{ObjectKey: uri}
}

// JoinObjectURIPath joins path parts into a single path string.
// Empty segments are filtered and a trailing "-" is removed.
func JoinObjectURIPath(parts []string, absolute bool) string {
	// Collect nonempty object URI path segments without surrounding slashes.
	filtered := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.Trim(p, "/")
		if p != "" {
			filtered = append(filtered, p)
		}
	}

	// Remove the trailing delimiter marker from the object URI path.
	if n := len(filtered); n > 0 && filtered[n-1] == "-" {
		filtered = filtered[:n-1]
	}

	// Join the object URI path segments and apply the requested absolute prefix.
	joined := strings.Join(filtered, PathSeparator)
	if joined != "" && absolute {
		return PathSeparator + joined
	}
	return joined
}
