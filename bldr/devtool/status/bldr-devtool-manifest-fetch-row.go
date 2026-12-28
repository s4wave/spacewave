package status

import (
	"strings"
)

// BldrDevtoolManifestState describes manifest fetch and build progress.
type BldrDevtoolManifestState int32

const (
	// BldrDevtoolManifestStateUnknown leaves manifest state unset.
	BldrDevtoolManifestStateUnknown BldrDevtoolManifestState = iota
	// BldrDevtoolManifestStateQueued means work is waiting to start.
	BldrDevtoolManifestStateQueued
	// BldrDevtoolManifestStateRunning means work is active.
	BldrDevtoolManifestStateRunning
	// BldrDevtoolManifestStateReady means the manifest is available.
	BldrDevtoolManifestStateReady
	// BldrDevtoolManifestStateError means the work failed.
	BldrDevtoolManifestStateError
	// BldrDevtoolManifestStateCanceled means the work was canceled.
	BldrDevtoolManifestStateCanceled
)

// String returns the stable display value.
func (s BldrDevtoolManifestState) String() string {
	switch s {
	case BldrDevtoolManifestStateQueued:
		return "queued"
	case BldrDevtoolManifestStateRunning:
		return "running"
	case BldrDevtoolManifestStateReady:
		return "ready"
	case BldrDevtoolManifestStateError:
		return "error"
	case BldrDevtoolManifestStateCanceled:
		return "canceled"
	default:
		return "unknown"
	}
}

// BldrDevtoolManifestFetchRow describes one manifest fetch status row.
type BldrDevtoolManifestFetchRow struct {
	// ID uniquely identifies the manifest fetch row.
	ID string
	// ManifestID identifies the manifest being fetched.
	ManifestID string
	// PlatformID is the target platform identifier.
	PlatformID string
	// BuildType selects the build profile.
	BuildType string
	// RemoteID identifies the remote source host, if any.
	RemoteID string
	// State is the current manifest fetch state.
	State BldrDevtoolManifestState
	// ReadyRefCount counts ready manifest references.
	ReadyRefCount int
	// ReadyRefs summarizes the ready manifest references.
	ReadyRefs string
	// LocalBuildIDs lists matching local build row IDs.
	LocalBuildIDs string
	// BlockedOnLocalBuild reports whether the fetch waits on an active local build.
	BlockedOnLocalBuild bool
	// Summary is a concise fetch status message.
	Summary string
	// Error holds the failure message when the fetch errored.
	Error string
}

func bldrDevtoolManifestFetchRowEqual(a, b BldrDevtoolManifestFetchRow) bool {
	return a.ID == b.ID &&
		a.ManifestID == b.ManifestID &&
		a.PlatformID == b.PlatformID &&
		a.BuildType == b.BuildType &&
		a.RemoteID == b.RemoteID &&
		a.State == b.State &&
		a.ReadyRefCount == b.ReadyRefCount &&
		a.ReadyRefs == b.ReadyRefs &&
		a.LocalBuildIDs == b.LocalBuildIDs &&
		a.BlockedOnLocalBuild == b.BlockedOnLocalBuild &&
		a.Summary == b.Summary &&
		a.Error == b.Error
}

func enrichManifestFetchRows(
	rows []BldrDevtoolManifestFetchRow,
	buildRows []BldrDevtoolManifestBuildRow,
) []BldrDevtoolManifestFetchRow {
	enriched := make([]BldrDevtoolManifestFetchRow, len(rows))
	for idx, row := range rows {
		enriched[idx] = enrichManifestFetchRow(row, buildRows)
	}
	return enriched
}

func enrichManifestFetchRow(
	row BldrDevtoolManifestFetchRow,
	buildRows []BldrDevtoolManifestBuildRow,
) BldrDevtoolManifestFetchRow {
	// Clear the manifest fetch row relationships before matching current builds.
	row.RemoteID = ""
	row.LocalBuildIDs = ""
	row.BlockedOnLocalBuild = false

	// Collect matching build IDs, remote IDs, and pending local build state.
	var buildIDs []string
	var remoteIDs []string
	seenRemotes := make(map[string]struct{})
	for _, buildRow := range buildRows {
		if !manifestFetchMatchesBuildRow(row, buildRow) {
			continue
		}
		buildIDs = append(buildIDs, buildRow.ID)
		if buildRow.RemoteID != "" {
			if _, ok := seenRemotes[buildRow.RemoteID]; !ok {
				seenRemotes[buildRow.RemoteID] = struct{}{}
				remoteIDs = append(remoteIDs, buildRow.RemoteID)
			}
		}
		if row.ReadyRefCount == 0 &&
			(buildRow.State == BldrDevtoolManifestStateQueued ||
				buildRow.State == BldrDevtoolManifestStateRunning) {
			row.BlockedOnLocalBuild = true
		}
	}

	// Publish the matching build and remote IDs in the manifest fetch row.
	row.LocalBuildIDs = strings.Join(buildIDs, ",")
	row.RemoteID = strings.Join(remoteIDs, ",")
	return row
}

func manifestFetchMatchesBuildRow(
	fetchRow BldrDevtoolManifestFetchRow,
	buildRow BldrDevtoolManifestBuildRow,
) bool {
	return fetchRow.ManifestID == buildRow.ManifestID &&
		manifestFetchPlatformMatches(fetchRow.PlatformID, buildRow.PlatformID) &&
		manifestFetchBuildTypeMatches(fetchRow.BuildType, buildRow.BuildType)
}

func manifestFetchPlatformMatches(fetchPlatformIDs string, buildPlatformID string) bool {
	for platformID := range strings.SplitSeq(fetchPlatformIDs, ",") {
		if strings.TrimSpace(platformID) == buildPlatformID {
			return true
		}
	}
	return false
}

func manifestFetchBuildTypeMatches(fetchBuildTypes string, buildType string) bool {
	// Match an unspecified manifest build type to the development build.
	if fetchBuildTypes == "" {
		return buildType == "dev"
	}

	// Read the manifest fetch build types to determine development and release selection.
	buildTypes := strings.Split(fetchBuildTypes, ",")
	hasDev := false
	hasRelease := false
	for _, rawBuildType := range buildTypes {
		switch strings.TrimSpace(rawBuildType) {
		case "dev":
			hasDev = true
		case "release":
			hasRelease = true
		}
	}

	// Prefer the release build when the manifest fetch requests both build types.
	if hasDev && hasRelease {
		return buildType == "release"
	}
	return strings.TrimSpace(buildTypes[0]) == buildType
}
