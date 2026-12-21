package space_world_ops

import (
	"context"
	"slices"
	"time"

	"github.com/pkg/errors"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
)

// InstallSpacePlugin installs a plugin in the Space, optionally pinning an
// immutable artifact. It reports whether the SpaceSettings changed.
//
// A pinned artifact moves to the front of the plugin's ordered installation
// list and retains one predecessor for its platform. Older pins for that
// platform are removed, but every other platform's pins keep their relative
// order. An earlier pin whose build object is gone is removed.
// Immutable manifests and build provenance remain in the World. The caller
// supplies the World transaction that commits the installation.
func InstallSpacePlugin(
	ctx context.Context,
	ws world.WorldState,
	sender peer.ID,
	pluginID, manifestKey string,
	ts time.Time,
) (bool, error) {
	// Require a plugin identity.
	if pluginID == "" {
		return false, errors.New("plugin_id is required")
	}

	// Read the current settings, which may not exist yet.
	settings, err := space_world.LookupSpaceSettingsBody(ctx, ws)
	if err != nil {
		return false, err
	}
	if settings == nil {
		settings = &space_world.SpaceSettings{}
	}

	// Retain the pinned artifact and its platform's immediate predecessor.
	keys := settings.GetPluginInstallations()[pluginID].GetManifestKeys()
	next := keys
	if manifestKey != "" {
		// Resolve the new pin's immutable artifact and platform.
		artifact, err := space_world.LookupSpacePluginManifest(ctx, ws, pluginID, manifestKey)
		if err != nil {
			return false, err
		}

		// Put the new pin first and filter earlier pins without reordering them.
		next = make([]string, 1, len(keys)+1)
		next[0] = manifestKey
		retainedPrevious := false
		for _, key := range keys {
			// Reinstalling the artifact moves its existing pin to the front.
			if key == manifestKey {
				continue
			}

			// Resolve each pin's platform through its immutable manifest.
			// Drop a pin whose build is gone: another member's prune from an
			// older snapshot can unlink a build this Space pinned since, and
			// refusing the install would stop every later deploy.
			previous, err := space_world.LookupSpacePluginManifest(ctx, ws, pluginID, key)
			if errors.Is(err, world.ErrObjectNotFound) {
				continue
			}
			if err != nil {
				return false, err
			}

			// Keep one rollback pin for this platform and every foreign pin.
			if previous.GetMeta().GetPlatformId() == artifact.GetMeta().GetPlatformId() {
				if retainedPrevious {
					continue
				}
				retainedPrevious = true
			}
			next = append(next, key)
		}
	}

	// Record the plugin, leaving an unchanged installation untouched.
	added := addSpacePluginIDs(settings, pluginID)
	if !added && slices.Equal(keys, next) {
		return false, nil
	}

	// Move the pinned artifact to the front.
	if manifestKey != "" {
		if settings.PluginInstallations == nil {
			settings.PluginInstallations = make(map[string]*space_world.SpacePluginInstallation)
		}
		settings.PluginInstallations[pluginID] = &space_world.SpacePluginInstallation{
			ManifestKeys: next,
		}
	}

	// Write the settings back through the operation.
	if _, _, err := SetSpaceSettings(ctx, ws, sender, DefaultSpaceSettingsObjectKey, settings, true, ts); err != nil {
		return false, err
	}
	return true, nil
}

// InstallSpaceCatalogPlugin adds pluginID to the Space backed by a
// CatalogManifestRef pointing at catalogSpaceID. When manifestKey is empty,
// the installation follows the catalog Space's latest revision for pluginID.
func InstallSpaceCatalogPlugin(
	ctx context.Context,
	ws world.WorldState,
	sender peer.ID,
	pluginID, catalogSpaceID, manifestKey string,
	ts time.Time,
) (bool, error) {
	// Require both plugin and catalog Space identities.
	if pluginID == "" {
		return false, errors.New("plugin_id is required")
	}
	if catalogSpaceID == "" {
		return false, errors.New("catalog_space_id is required")
	}

	// Read the current SpaceSettings, creating an empty value when absent.
	settings, err := space_world.LookupSpaceSettingsBody(ctx, ws)
	if err != nil {
		return false, err
	}
	if settings == nil {
		settings = &space_world.SpaceSettings{}
	}

	// Build the desired catalog reference and check for an unchanged entry.
	wantRef := &space_world.CatalogManifestRef{
		CatalogSpaceId: catalogSpaceID,
		ManifestKey:    manifestKey,
		FollowLatest:   manifestKey == "",
	}
	added := addSpacePluginIDs(settings, pluginID)
	existing := settings.GetPluginInstallations()[pluginID]
	if !added && existing != nil && len(existing.GetCatalogRefs()) == 1 && existing.GetCatalogRefs()[0].EqualVT(wantRef) {
		return false, nil
	}

	// Preserve existing local manifest keys as ordered offline fallback.
	if settings.PluginInstallations == nil {
		settings.PluginInstallations = make(map[string]*space_world.SpacePluginInstallation)
	}
	var fallbackKeys []string
	if existing != nil {
		fallbackKeys = existing.GetManifestKeys()
	}
	settings.PluginInstallations[pluginID] = &space_world.SpacePluginInstallation{
		ManifestKeys: fallbackKeys,
		CatalogRefs:  []*space_world.CatalogManifestRef{wantRef},
	}

	// Commit the updated SpaceSettings through the standard operation.
	if _, _, err := SetSpaceSettings(ctx, ws, sender, DefaultSpaceSettingsObjectKey, settings, true, ts); err != nil {
		return false, err
	}
	return true, nil
}
