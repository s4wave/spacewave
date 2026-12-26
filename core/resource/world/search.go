package resource_world

import (
	"context"
	"strings"

	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

// searchPageSize is the default number of matches in one search page.
const searchPageSize = 100

// searchObjectsWithType streams the objects of the request's type whose key or
// title holds the query, ignoring case. It walks the type index in steps of
// one page size, reads titles only for the step at hand, and sends each page as
// it fills, so the first page costs the index steps that fill it and the
// client's flow control bounds how far the walk runs ahead.
func searchObjectsWithType(
	ctx context.Context,
	traits *typeTraitCache,
	ws world.WorldState,
	req *s4wave_world.SearchObjectsWithTypeRequest,
	send func(*s4wave_world.SearchObjectsWithTypeResponse) error,
) error {
	// Validate the type and choose the page size.
	typeID := req.GetTypeId()
	if typeID == "" {
		return world_types.ErrTypeIDEmpty
	}
	pageSize := req.GetPageSize()
	if pageSize == 0 {
		pageSize = searchPageSize
	}
	pageSize = min(pageSize, world_types.ObjectTypePageLimit)

	// Load the type traits and normalize the query once.
	tr, err := traits.get(ctx, typeID)
	if err != nil {
		return err
	}
	query := strings.ToLower(req.GetQuery())
	queryASCII := isASCII(query)

	// Walk the type index one step at a time, sending each full page.
	page := &s4wave_world.SearchObjectsWithTypeResponse{}
	var startAfter string
	for {
		// Read one index step and what its bodies declare.
		keys, more, err := ws.ListObjectsWithType(ctx, typeID, startAfter, pageSize)
		if err != nil {
			return err
		}
		ds, err := objectDeclarations(ctx, ws, tr, keys)
		if err != nil {
			return err
		}

		// Collect the step's matches, sending the page when it fills.
		for i, key := range keys {
			var d *s4wave_world.ObjectDeclaration
			if ds != nil {
				d = ds[i]
			}
			title := d.GetTitle()
			if query != "" && !containsLowerFold(key, query, queryASCII) && !containsLowerFold(title, query, queryASCII) {
				continue
			}
			page.ObjectKeys = append(page.ObjectKeys, key)
			if tr.traits.GetTitled() {
				page.Titles = append(page.Titles, title)
			}
			if tr.traits.GetStateful() {
				page.States = append(page.States, d.GetState())
			}
			if len(page.ObjectKeys) == int(pageSize) {
				if err := send(page); err != nil {
					return err
				}
				page = &s4wave_world.SearchObjectsWithTypeResponse{}
			}
		}

		// Stop at the end of the type, or resume after the step's last key.
		if !more || len(keys) == 0 {
			break
		}
		startAfter = keys[len(keys)-1]
	}

	// Send the last partial page.
	if len(page.ObjectKeys) == 0 {
		return nil
	}
	return send(page)
}

// isASCII reports whether s contains only single-byte ASCII characters.
func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// asciiLower returns the lowercase ASCII byte for b.
func asciiLower(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

// containsLowerFold reports whether s contains lowerQuery (already lowercased),
// using a zero-allocation ASCII scan when both inputs are ASCII.
func containsLowerFold(s, lowerQuery string, queryASCII bool) bool {
	// Handle empty and non-ASCII queries before the ASCII length check and scan,
	// since lowercasing some Unicode runes expands their UTF-8 byte length.
	if lowerQuery == "" {
		return true
	}
	if !queryASCII || !isASCII(s) {
		return strings.Contains(strings.ToLower(s), lowerQuery)
	}
	if len(lowerQuery) > len(s) {
		return false
	}

	// Scan s in place with ASCII case folding so matching allocates nothing.
	first := lowerQuery[0]
	limit := len(s) - len(lowerQuery)
	for i := 0; i <= limit; i++ {
		if asciiLower(s[i]) != first {
			continue
		}
		j := 1
		for j < len(lowerQuery) && asciiLower(s[i+j]) == lowerQuery[j] {
			j++
		}
		if j == len(lowerQuery) {
			return true
		}
	}
	return false
}
