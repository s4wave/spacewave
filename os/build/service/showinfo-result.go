package os_build_service

// ShowInfoResult holds raw Buildroot make show-info JSON output together with
// the olddefconfig-normalized Buildroot .config bytes read back from the same
// offline sandbox run.
type ShowInfoResult struct {
	// RawJSON is the raw JSON output emitted by Buildroot make show-info.
	RawJSON []byte
	// ResolvedConfig is the olddefconfig-normalized Buildroot .config bytes when produced.
	ResolvedConfig []byte
}
