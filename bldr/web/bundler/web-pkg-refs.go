package bldr_web_bundler

import (
	"slices"
	"strings"

	web_pkg "github.com/s4wave/spacewave/bldr/web/pkg"
)

// WebPkgRefConfigSlice is a slice of WebPkgRefConfig.
type WebPkgRefConfigSlice []*WebPkgRefConfig

// AppendWebPkgRefConfig appends a web pkg ref to the slice.
// Merges with any existing definition for that web pkg id.
//
// Returns true if any changes were made.
func (sl WebPkgRefConfigSlice) AppendWebPkgRefConfig(addConf *WebPkgRefConfig) (WebPkgRefConfigSlice, bool) {
	// Require a package ID before merging its reference configuration.
	if addConf.GetId() == "" {
		return sl, false
	}

	// check if the ref already exists
	var ref *WebPkgRefConfig
	var dirty bool
	for _, sref := range sl {
		if sref.GetId() == addConf.GetId() {
			ref = sref
			break
		}
	}

	// Insert a new package reference or merge its exclusions and imports.
	if ref == nil {
		sl = append(sl, addConf.CloneVT())
		slices.SortFunc(sl, func(a, b *WebPkgRefConfig) int {
			return strings.Compare(a.GetId(), b.GetId())
		})
		dirty = true
	} else {
		if addConf.GetExclude() && !ref.GetExclude() {
			dirty = true
			ref.Exclude = true
		}
		seen := make(map[string]struct{}, len(ref.Imports))
		for _, imp := range ref.Imports {
			seen[imp] = struct{}{}
		}
		for _, addImport := range addConf.GetImports() {
			if _, ok := seen[addImport]; !ok {
				seen[addImport] = struct{}{}
				dirty = true
				ref.Imports = append(ref.Imports, addImport)
			}
		}
		if dirty {
			slices.Sort(ref.Imports)
		}
	}

	return sl, dirty
}

// MergeWebPkgRefConfigImports merges declared config imports into resolved web
// package refs. Config imports are package-root-relative entry files and apply
// everywhere a WebPkgRefConfig is consumed. Callers that already resolved
// package roots call MergeWebPkgRefConfigImports instead of rebuilding the
// merge policy locally.
func MergeWebPkgRefConfigImports(refs web_pkg.WebPkgRefSlice, configs []*WebPkgRefConfig) web_pkg.WebPkgRefSlice {
	// Return early when either side has nothing to merge.
	if len(refs) == 0 || len(configs) == 0 {
		return refs
	}

	// Clone config entries before compacting so caller-owned configs are not
	// mutated in place.
	cloned := make([]*WebPkgRefConfig, len(configs))
	for i, c := range configs {
		if c != nil {
			cloned[i] = c.CloneVT()
		}
	}

	// Index existing refs by package ID once so merging stays linear in refs+configs.
	refByID := make(map[string]*web_pkg.WebPkgRef, len(refs))
	for _, ref := range refs {
		if ref != nil && ref.GetWebPkgId() != "" {
			refByID[ref.GetWebPkgId()] = ref
		}
	}

	// Merge compacted config imports into each matching package reference.
	for _, conf := range CompactWebPkgRefConfigs(cloned) {
		if conf.GetId() == "" || conf.GetExclude() || len(conf.GetImports()) == 0 {
			continue
		}

		ref := refByID[conf.GetId()]
		if ref == nil {
			continue
		}

		seen := make(map[string]struct{}, len(ref.Imports)+len(conf.GetImports()))
		for _, imp := range ref.Imports {
			seen[imp] = struct{}{}
		}
		var added bool
		for _, imp := range conf.GetImports() {
			if imp == "" {
				continue
			}
			if _, ok := seen[imp]; !ok {
				seen[imp] = struct{}{}
				ref.Imports = append(ref.Imports, imp)
				added = true
			}
		}
		if added {
			slices.Sort(ref.Imports)
		}
	}

	return refs
}

// ToIdList converts the list to the esbuild externalize list.
func (sl WebPkgRefConfigSlice) ToIdList() []string {
	// Collect the package IDs for the externalize list.
	out := make([]string, 0, len(sl))
	for _, v := range sl {
		out = append(out, v.GetId())
	}

	// Sort and deduplicate the external package IDs.
	slices.Sort(out)
	out = slices.Compact(out)
	return out
}

// ExcludedWebPkgIDs returns the set of web pkg IDs that have exclude=true.
func ExcludedWebPkgIDs(refs []*WebPkgRefConfig) map[string]struct{} {
	out := make(map[string]struct{})
	for _, ref := range refs {
		if ref.GetExclude() {
			out[ref.GetId()] = struct{}{}
		}
	}
	return out
}

// SortWebPkgRefConfigs sorts the list of ref configs by web pkg id.
func SortWebPkgRefConfigs(refs []*WebPkgRefConfig) {
	slices.SortStableFunc(refs, func(a, b *WebPkgRefConfig) int {
		return strings.Compare(a.GetId(), b.GetId())
	})
}

// CompactWebPkgRefConfigs compacts the list of ref configs by web pkg id.
// Merges together entries with the same ID in-place.
func CompactWebPkgRefConfigs(refs []*WebPkgRefConfig) []*WebPkgRefConfig {
	// Keep reference lists that cannot contain duplicate package IDs.
	if len(refs) <= 1 {
		return refs
	}

	// Sort by ID first to process duplicates together.
	SortWebPkgRefConfigs(refs)

	// Iterate through each run of identical IDs once, deduplicating imports
	// across the whole group before sorting once per unique package ID.
	writeIdx := 0
	for readIdx := 0; readIdx < len(refs); {
		if refs[readIdx].GetId() == "" {
			readIdx++
			continue
		}

		groupEnd := readIdx + 1
		id := refs[readIdx].GetId()
		for groupEnd < len(refs) && refs[groupEnd].GetId() == id {
			groupEnd++
		}

		prev := refs[readIdx]
		if groupEnd > readIdx+1 {
			seen := make(map[string]struct{}, len(prev.Imports))
			for _, imp := range prev.Imports {
				seen[imp] = struct{}{}
			}
			for j := readIdx + 1; j < groupEnd; j++ {
				curr := refs[j]
				if curr.GetExclude() {
					prev.Exclude = true
				}
				for _, imp := range curr.GetImports() {
					if _, ok := seen[imp]; !ok {
						seen[imp] = struct{}{}
						prev.Imports = append(prev.Imports, imp)
					}
				}
			}
			slices.Sort(prev.Imports)
		}
		refs[writeIdx] = prev
		writeIdx++
		readIdx = groupEnd
	}
	clear(refs[writeIdx:])

	// Return the compacted slice.
	return refs[:writeIdx]
}
