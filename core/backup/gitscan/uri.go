package backup_gitscan

import (
	"strings"

	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

// gitRemoteURLPrefix is the scheme used by Spacewave Git remotes.
const gitRemoteURLPrefix = "spacewave://"

// ParseSpacewaveGitURL parses a Spacewave Git remote URL into a Device-portable
// CrossSpaceRef. It accepts short spacewave://<space>/<object-key>,
// session-qualified spacewave:///u/<n>/so/<space>/-/<object-key>, and
// cross-Space space://<space>/-/<object-key> forms.
func ParseSpacewaveGitURL(rawURL string) (*s4wave_space.CrossSpaceRef, bool) {
	// Accept canonical space:// cross-Space URIs via ParseSpacewaveURI.
	trimmed := strings.TrimSpace(rawURL)
	if strings.HasPrefix(trimmed, s4wave_space.CrossSpaceURIScheme) {
		parsed, err := s4wave_space.ParseSpacewaveURI(trimmed)
		if err != nil || parsed.SpaceID == "" || len(parsed.Segments) == 0 || parsed.Segments[0] == "" {
			return nil, false
		}
		subpath := ""
		if len(parsed.Segments) > 1 {
			subpath = strings.Join(parsed.Segments[1:], "/")
		}
		return &s4wave_space.CrossSpaceRef{
			SpaceId:   parsed.SpaceID,
			ObjectKey: parsed.Segments[0],
			Subpath:   subpath,
		}, true
	}

	// Reject non-spacewave:// URLs such as https:// or git@github.com.
	addr, ok := strings.CutPrefix(trimmed, gitRemoteURLPrefix)
	if !ok || addr == "" {
		return nil, false
	}

	// Parse session-qualified spacewave:///u/<n>/so/<space>/-/<object-key>.
	if strings.HasPrefix(addr, "/u/") {
		parsed, err := s4wave_space.ParseSpacewaveURI(addr)
		if err != nil || parsed.SpaceID == "" || len(parsed.Segments) == 0 || parsed.Segments[0] == "" {
			return nil, false
		}
		subpath := ""
		if len(parsed.Segments) > 1 {
			subpath = strings.Join(parsed.Segments[1:], "/")
		}
		return &s4wave_space.CrossSpaceRef{
			SpaceId:   parsed.SpaceID,
			ObjectKey: parsed.Segments[0],
			Subpath:   subpath,
		}, true
	}

	// Parse short spacewave://<space>/<object-key>.
	spacePart, objPart, ok := strings.Cut(addr, "/")
	if !ok || spacePart == "" || objPart == "" {
		return nil, false
	}
	spaceID := s4wave_space.UnescapeURIPart(spacePart)
	objectKey := s4wave_space.UnescapeURIPart(objPart)
	if spaceID == "" || objectKey == "" {
		return nil, false
	}
	return &s4wave_space.CrossSpaceRef{
		SpaceId:   spaceID,
		ObjectKey: objectKey,
	}, true
}
