package web_pkg

import (
	"slices"
	"strings"
)

// WebPkgRefSlice is a slice of WebPkgRef.
type WebPkgRefSlice []*WebPkgRef

// AppendWebPkgRef appends a web pkg ref to the slice.
// Merges with any existing definition for that web pkg id.
//
// Returns true if any changes were made.
func (sl WebPkgRefSlice) AppendWebPkgRef(webPkgID, webPkgRoot, importPath string) (WebPkgRefSlice, bool) {
	// Merge the package root before locating its import list.
	sl, dirty := sl.AppendWebPkgRoot(webPkgID, webPkgRoot)
	ref, _ := FindWebPkgRef(sl, webPkgID)
	if ref == nil || importPath == "" {
		return sl, dirty
	}

	// Merge the import path into the package reference in sorted order.
	if !slices.Contains(ref.Imports, importPath) {
		ref.Imports = append(ref.Imports, importPath)
		slices.Sort(ref.Imports)
		dirty = true
	}

	return sl, dirty
}

// AppendWebPkgRoot appends a web pkg root to the slice.
// Merges with any existing definition for that web pkg id.
//
// Returns true if any changes were made.
func (sl WebPkgRefSlice) AppendWebPkgRoot(webPkgID, webPkgRoot string) (WebPkgRefSlice, bool) {
	// Leave the reference slice unchanged for an empty package identifier.
	if webPkgID == "" {
		return sl, false
	}

	// Create a sorted package reference when its identifier is new.
	ref, _ := FindWebPkgRef(sl, webPkgID)
	if ref == nil {
		sl = append(sl, &WebPkgRef{
			WebPkgId:   webPkgID,
			WebPkgRoot: webPkgRoot,
		})
		slices.SortFunc(sl, func(a, b *WebPkgRef) int {
			return strings.Compare(a.WebPkgId, b.WebPkgId)
		})
		return sl, true
	}

	// Preserve the package root when the incoming root adds no information.
	if webPkgRoot == "" || ref.WebPkgRoot == webPkgRoot {
		return sl, false
	}

	// Replace the existing package root with the incoming root.
	ref.WebPkgRoot = webPkgRoot
	return sl, true
}

// AppendWebPkgRefValue appends a web pkg ref value to the slice.
// Merges roots, imports, and cross refs with any existing definition.
//
// Returns true if any changes were made.
func (sl WebPkgRefSlice) AppendWebPkgRefValue(add *WebPkgRef) (WebPkgRefSlice, bool) {
	// Leave the reference slice unchanged when no reference was provided.
	if add == nil {
		return sl, false
	}

	// Merge the incoming root and locate the package reference to update.
	sl, dirty := sl.AppendWebPkgRoot(add.GetWebPkgId(), add.GetWebPkgRoot())
	ref, _ := FindWebPkgRef(sl, add.GetWebPkgId())
	if ref == nil {
		return sl, dirty
	}

	// Merge distinct imports into the package reference in sorted order.
	seenImports := make(map[string]struct{}, len(ref.Imports))
	for _, imp := range ref.Imports {
		seenImports[imp] = struct{}{}
	}
	for _, imp := range add.GetImports() {
		if _, ok := seenImports[imp]; ok {
			continue
		}
		seenImports[imp] = struct{}{}
		ref.Imports = append(ref.Imports, imp)
		dirty = true
	}
	if dirty {
		slices.Sort(ref.Imports)
	}

	// Merge distinct cross references into the package reference in sorted order.
	crossRefsDirty := false
	seenCross := make(map[string]struct{}, len(ref.CrossRefs))
	for _, crossRef := range ref.CrossRefs {
		seenCross[crossRef] = struct{}{}
	}
	for _, crossRef := range add.GetCrossRefs() {
		if _, ok := seenCross[crossRef]; ok {
			continue
		}
		seenCross[crossRef] = struct{}{}
		ref.CrossRefs = append(ref.CrossRefs, crossRef)
		crossRefsDirty = true
	}
	if crossRefsDirty {
		slices.Sort(ref.CrossRefs)
		dirty = true
	}

	return sl, dirty
}

// FilterExcluded returns a new slice with web pkg refs whose IDs are NOT in the excluded set.
func (sl WebPkgRefSlice) FilterExcluded(excludedIDs map[string]struct{}) WebPkgRefSlice {
	if len(excludedIDs) == 0 {
		return sl
	}
	out := make(WebPkgRefSlice, 0, len(sl))
	for _, ref := range sl {
		if _, excluded := excludedIDs[ref.GetWebPkgId()]; !excluded {
			out = append(out, ref)
		}
	}
	return out
}

// SortWebPkgRefs sorts the list of refs by web pkg id.
func SortWebPkgRefs(refs []*WebPkgRef) {
	slices.SortStableFunc(refs, func(a, b *WebPkgRef) int {
		return strings.Compare(a.WebPkgId, b.WebPkgId)
	})
}

// FindWebPkgRef finds the web pkg ref with the given web pkg id.
//
// Returns the index or -1 if not found.
func FindWebPkgRef(sl []*WebPkgRef, webPkgID string) (*WebPkgRef, int) {
	for i, v := range sl {
		if v.WebPkgId == webPkgID {
			return v, i
		}
	}
	return nil, -1
}

// ToWebPkgIDList returns a sorted, deduplicated list of web pkg ids from the slice.
func (sl WebPkgRefSlice) ToWebPkgIDList() []string {
	// Return no identifiers for an empty package reference slice.
	if len(sl) == 0 {
		return nil
	}

	// Extract all web pkg ids
	ids := make([]string, 0, len(sl))
	for _, ref := range sl {
		if webPkgID := ref.GetWebPkgId(); webPkgID != "" {
			ids = append(ids, webPkgID)
		}
	}

	// sort the ids
	slices.Sort(ids)

	// remove duplicates
	return slices.Compact(ids)
}

// ContainsWebPkgIDs checks that every web pkg id in refs is in the slice.
func (sl WebPkgRefSlice) ContainsWebPkgIDs(refs []*WebPkgRef) bool {
	// Index the ids already in the slice.
	ids := make(map[string]struct{}, len(sl))
	for _, ref := range sl {
		ids[ref.GetWebPkgId()] = struct{}{}
	}

	// Report the first id that the slice is missing.
	for _, ref := range refs {
		if _, ok := ids[ref.GetWebPkgId()]; !ok {
			return false
		}
	}
	return true
}
