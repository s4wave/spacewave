package plugin_host_scheduler

// pluginReference identifies one logical binding and optional immutable executable.
// Latest and pinned requests never share a runtime, even when their source plugin matches.
type pluginReference struct {
	// pluginID identifies the plugin manifest family.
	pluginID string
	// instanceKey identifies the caller's authorized plugin binding.
	instanceKey string
	// manifestRoot selects an exact manifest content hash. An empty
	// manifestRoot follows updates.
	manifestRoot string
	// assetsOnly mounts the files of manifestRoot without running it, so a
	// reader of those files never starts a second worker of the root.
	assetsOnly bool
}

// String identifies this reference in scheduler diagnostics.
func (k pluginReference) String() string {
	key := pluginInstanceKey(k.pluginID, k.instanceKey)
	if k.manifestRoot != "" {
		key += "@" + k.manifestRoot
	}
	if k.assetsOnly {
		key += "#assets"
	}
	return key
}

// executionKey gives pinned versions independent host workers within the same
// binding, and a pinned mount its own worker beside a run of the same root.
func (k pluginReference) executionKey() string {
	if k.manifestRoot == "" {
		return k.instanceKey
	}
	if k.assetsOnly {
		return k.instanceKey + "/assets/" + k.manifestRoot
	}
	return k.instanceKey + "/manifest/" + k.manifestRoot
}
