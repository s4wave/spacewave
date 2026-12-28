package s4wave_space

import (
	"path"
	"strings"
)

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
