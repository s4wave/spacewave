package os_build

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strconv"
	"strings"

	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
)

// KernelConfigInputs holds the pinned Linux kernel configuration inputs whose
// contents are not captured by Buildroot .config symbol lines alone.
type KernelConfigInputs struct {
	// LinuxConfigDigest is the explicit workspace or BuildSpec Linux config digest pin.
	LinuxConfigDigest string
	// LinuxRevision is the explicit workspace or BuildSpec Linux kernel revision pin.
	LinuxRevision string
	// Files maps each pinned kernel config path (such as "cfg/linux.fragment",
	// "cfg/linux.config", or a path referenced by BR2_LINUX_KERNEL_* options) to
	// its exact bytes or immutable digest bytes.
	Files map[string][]byte
}

// HashKernelConfigInputs computes a deterministic SHA-256 hex digest over all
// non-empty pinned kernel config inputs, or "" when none are present.
func HashKernelConfigInputs(in KernelConfigInputs) string {
	// Return empty when neither explicit kernel pins nor pinned kernel files exist.
	cfgDigest := strings.TrimSpace(in.LinuxConfigDigest)
	rev := strings.TrimSpace(in.LinuxRevision)
	if cfgDigest == "" && rev == "" && len(in.Files) == 0 {
		return ""
	}

	// Hash explicit pins and sorted file entries with length-prefixed framing.
	h := sha256.New()
	writeField := func(key string, val []byte) {
		// Write length-prefixed key and value bytes into the SHA-256 stream.
		_, _ = h.Write([]byte(key))
		_, _ = h.Write([]byte("="))
		_, _ = h.Write([]byte(strconv.Itoa(len(val))))
		_, _ = h.Write([]byte(":"))
		_, _ = h.Write(val)
		_, _ = h.Write([]byte("\n"))
	}
	if cfgDigest != "" {
		writeField("linux_config_digest", []byte(cfgDigest))
	}
	if rev != "" {
		writeField("linux_revision", []byte(rev))
	}
	for _, k := range slices.Sorted(maps.Keys(in.Files)) {
		writeField("file:"+k, in.Files[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ApplyKernelConfigPin folds kernelDigest into pins.PackageConfigDigests["linux"]
// when kernelDigest is non-empty, preserving any existing linux config digest.
func ApplyKernelConfigPin(pins *os_build_showinfo.BuildPins, kernelDigest string) {
	// Ignore nil pins or empty kernel digests.
	trimmed := strings.TrimSpace(kernelDigest)
	if pins == nil || trimmed == "" {
		return
	}

	// Attach or combine kernelDigest into the linux package config digest entry.
	if pins.PackageConfigDigests == nil {
		pins.PackageConfigDigests = make(map[string]string)
	}
	existing := strings.TrimSpace(pins.PackageConfigDigests["linux"])
	if existing == "" || existing == trimmed {
		pins.PackageConfigDigests["linux"] = trimmed
		return
	}
	pins.PackageConfigDigests["linux"] = hashConfigLines([]string{
		"existing=" + existing,
		"kernel=" + trimmed,
	})
}

// ExtractKernelConfigPaths parses BR2_LINUX_KERNEL_CUSTOM_CONFIG_FILE and
// BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES from a Buildroot .config and returns
// the deduplicated, sorted list of referenced config paths.
func ExtractKernelConfigPaths(rawConfig []byte) []string {
	// Track the last assignment for each kernel config path symbol (Kconfig semantics).
	var customPath string
	var fragmentPaths []string
	for line := range strings.Lines(string(rawConfig)) {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "# BR2_LINUX_KERNEL_CUSTOM_CONFIG_FILE is not set":
			customPath = ""
		case trimmed == "# BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES is not set":
			fragmentPaths = nil
		case strings.HasPrefix(trimmed, "BR2_LINUX_KERNEL_CUSTOM_CONFIG_FILE="):
			val := strings.TrimSpace(strings.Trim(strings.TrimPrefix(trimmed, "BR2_LINUX_KERNEL_CUSTOM_CONFIG_FILE="), `"`))
			customPath = val
		case strings.HasPrefix(trimmed, "BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES="):
			val := strings.TrimSpace(strings.Trim(strings.TrimPrefix(trimmed, "BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES="), `"`))
			fragmentPaths = strings.Fields(val)
		}
	}

	// Collect, deduplicate, and sort all non-empty referenced kernel config paths.
	seen := make(map[string]struct{}, len(fragmentPaths)+1)
	out := make([]string, 0, len(fragmentPaths)+1)
	addPath := func(p string) {
		// Trim and append p once if it is non-empty and unseen.
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if _, dup := seen[p]; dup {
			return
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	addPath(customPath)
	for _, p := range fragmentPaths {
		addPath(p)
	}
	slices.Sort(out)
	return out
}

// TransitivePredecessors returns every transitive dependency of pkgName in
// graph.Order topological order, excluding pkgName itself.
func TransitivePredecessors(graph *os_build_showinfo.PackageGraph, pkgName string) []string {
	// Return nil when the graph does not contain pkgName.
	if graph == nil {
		return nil
	}
	root, ok := graph.Nodes[pkgName]
	if !ok || len(root.Dependencies) == 0 {
		return nil
	}

	// Traverse forward dependency edges via BFS to collect all ancestors.
	visited := make(map[string]struct{})
	queue := slices.Clone(root.Dependencies)
	for _, dep := range queue {
		visited[dep] = struct{}{}
	}
	for head := 0; head < len(queue); head++ {
		node := graph.Nodes[queue[head]]
		if node == nil {
			continue
		}
		for _, dep := range node.Dependencies {
			if _, seen := visited[dep]; seen {
				continue
			}
			visited[dep] = struct{}{}
			queue = append(queue, dep)
		}
	}

	// Project the visited ancestor set onto graph.Order for deterministic order.
	out := make([]string, 0, len(visited))
	for _, name := range graph.Order {
		if _, isAnc := visited[name]; isAnc {
			out = append(out, name)
		}
	}
	return out
}

// BuildConfigPins partitions a Buildroot .config into global non-package
// options (GlobalConfigDigest) and per-package options (PackageConfigDigests)
// so leaf, library, and package-removal edits match show-info reuse keys.
func BuildConfigPins(
	rawConfig []byte,
	graph *os_build_showinfo.PackageGraph,
	basePins *os_build_showinfo.BuildPins,
) (*os_build_showinfo.BuildPins, error) {
	// Clone base pins and prepare the package symbol ownership index.
	if basePins == nil {
		return nil, ErrInvalidSpec
	}
	pins := &os_build_showinfo.BuildPins{
		GlobalConfigDigest:   basePins.GlobalConfigDigest,
		BuildrootRevision:    basePins.BuildrootRevision,
		SkiffOSRevision:      basePins.SkiffOSRevision,
		ContainerImageDigest: basePins.ContainerImageDigest,
		BuildEnvDigest:       basePins.BuildEnvDigest,
		ResolverVersion:      basePins.ResolverVersion,
		PackageConfigDigests: maps.Clone(basePins.PackageConfigDigests),
		PatchDigests:         maps.Clone(basePins.PatchDigests),
		HashFileDigests:      maps.Clone(basePins.HashFileDigests),
		SourceDigests:        maps.Clone(basePins.SourceDigests),
	}
	if pins.PackageConfigDigests == nil {
		pins.PackageConfigDigests = make(map[string]string)
	}

	// Classify each active or explicitly-unset config line into global vs package bucket.
	index := buildPackageSymbolIndex(graph)
	globalLines := make([]string, 0)
	pkgLines := make(map[string][]string)
	for line := range strings.Lines(string(rawConfig)) {
		trimmed := strings.TrimSpace(line)
		sym, ok := parseConfigLineSymbol(trimmed)
		if !ok {
			continue
		}
		if owner, exclusive := index.ownerForSymbol(sym); exclusive {
			pkgLines[owner] = append(pkgLines[owner], trimmed)
			continue
		}
		if isDisabledStandalonePackageLine(trimmed, sym) {
			continue
		}
		globalLines = append(globalLines, trimmed)
	}

	// Hash sorted global lines into GlobalConfigDigest and per-package lines into PackageConfigDigests.
	slices.Sort(globalLines)
	pins.GlobalConfigDigest = hashConfigLines(globalLines)
	for _, pkg := range slices.Sorted(maps.Keys(pkgLines)) {
		lines := pkgLines[pkg]
		slices.Sort(lines)
		existing := pins.PackageConfigDigests[pkg]
		if existing != "" {
			lines = append(lines, "extra_digest="+existing)
		}
		pins.PackageConfigDigests[pkg] = hashConfigLines(lines)
	}
	return pins, nil
}

// FilterBuildrootConfigForPackage returns a deterministic Buildroot .config
// tailored to pkgName that keeps all global options and all package options for
// pkgName and its transitive predecessors while setting unrelated exclusive
// package toggles to "is not set" so unrelated edits preserve exact Forge reuse.
func FilterBuildrootConfigForPackage(
	rawConfig []byte,
	graph *os_build_showinfo.PackageGraph,
	pkgName string,
) []byte {
	// Return the original config unchanged when graph or pkgName is unavailable.
	if graph == nil {
		return slices.Clone(rawConfig)
	}
	if _, ok := graph.Nodes[pkgName]; !ok {
		return slices.Clone(rawConfig)
	}

	// Build the set of packages whose config symbols must remain active for pkgName.
	keep := make(map[string]struct{})
	keep[pkgName] = struct{}{}
	for _, anc := range TransitivePredecessors(graph, pkgName) {
		keep[anc] = struct{}{}
	}
	index := buildPackageSymbolIndex(graph)

	// Rewrite exclusive symbols belonging to non-predecessor packages cleanly.
	var b strings.Builder
	b.Grow(len(rawConfig))
	for line := range strings.Lines(string(rawConfig)) {
		trimmed := strings.TrimRight(line, "\r\n")
		sym, ok := parseConfigLineSymbol(strings.TrimSpace(trimmed))
		if !ok {
			b.WriteString(trimmed)
			b.WriteByte('\n')
			continue
		}
		owner, exclusive := index.ownerForSymbol(sym)
		if !exclusive {
			b.WriteString(trimmed)
			b.WriteByte('\n')
			continue
		}
		if _, active := keep[owner]; active {
			b.WriteString(trimmed)
			b.WriteByte('\n')
			continue
		}
		// Keep the top-level package symbol explicitly unset and drop dependent sub-options.
		if sym == index.rootSymbolForPackage(owner) {
			b.WriteString("# " + sym + " is not set\n")
		}
	}
	return []byte(b.String())
}

// packageSymbolIndex maps Buildroot Kconfig prefixes to exclusive owning packages.
type packageSymbolIndex struct {
	// exact maps exact Kconfig root symbol (e.g. BR2_PACKAGE_BUSYBOX) to package name.
	exact map[string]string
	// prefixes holds sorted longest-first (prefix, pkgName) pairs for sub-options.
	prefixes []symbolPrefixOwner
	// pkgRoot maps package name to its primary BR2_PACKAGE_<SYM> symbol.
	pkgRoot map[string]string
}

// symbolPrefixOwner pairs a Kconfig symbol prefix with its owning package name.
type symbolPrefixOwner struct {
	// prefix is the uppercase Kconfig prefix including trailing underscore.
	prefix string
	// pkg is the owning Buildroot package name.
	pkg string
}

// buildPackageSymbolIndex constructs the Kconfig symbol ownership table for graph.
func buildPackageSymbolIndex(graph *os_build_showinfo.PackageGraph) *packageSymbolIndex {
	// Initialize empty maps when graph is nil.
	idx := &packageSymbolIndex{
		exact:   make(map[string]string),
		pkgRoot: make(map[string]string),
	}
	if graph == nil {
		return idx
	}

	// Register each non-rootfs, non-virtual package's primary BR2_PACKAGE_ symbol.
	for _, pkgName := range graph.Order {
		node := graph.Nodes[pkgName]
		if node == nil || node.Type == "rootfs" || node.Virtual {
			continue
		}
		if pkgName == "linux" {
			idx.exact["BR2_LINUX_KERNEL"] = "linux"
			idx.pkgRoot["linux"] = "BR2_LINUX_KERNEL"
			idx.prefixes = append(idx.prefixes, symbolPrefixOwner{prefix: "BR2_LINUX_KERNEL_", pkg: "linux"})
			continue
		}
		sym := packageToKconfigSymbol(pkgName)
		if sym == "" {
			continue
		}
		idx.exact[sym] = pkgName
		idx.pkgRoot[pkgName] = sym
		idx.prefixes = append(idx.prefixes, symbolPrefixOwner{prefix: sym + "_", pkg: pkgName})
	}

	// Sort prefixes longest-first so BR2_PACKAGE_FOO_BAR_ matches foo-bar before foo.
	slices.SortFunc(idx.prefixes, func(a, b symbolPrefixOwner) int {
		if len(a.prefix) != len(b.prefix) {
			return len(b.prefix) - len(a.prefix)
		}
		return strings.Compare(a.prefix, b.prefix)
	})
	return idx
}

// rootSymbolForPackage returns the primary Kconfig toggle symbol for pkgName.
func (idx *packageSymbolIndex) rootSymbolForPackage(pkgName string) string {
	return idx.pkgRoot[pkgName]
}

// ownerForSymbol returns the exclusive owning package for a Buildroot Kconfig symbol.
func (idx *packageSymbolIndex) ownerForSymbol(sym string) (string, bool) {
	// Virtual-provider and architecture/toolchain/rootfs globals stay global.
	if strings.HasPrefix(sym, "BR2_PACKAGE_HAS_") ||
		strings.HasPrefix(sym, "BR2_PACKAGE_PROVIDES_") ||
		strings.HasPrefix(sym, "BR2_PACKAGE_SKELETON") ||
		strings.HasPrefix(sym, "BR2_PACKAGE_HOST_GO_") ||
		strings.HasPrefix(sym, "BR2_PACKAGE_HOST_TOOLCHAIN") {
		return "", false
	}
	if owner, ok := idx.exact[sym]; ok {
		return owner, true
	}
	for _, p := range idx.prefixes {
		if strings.HasPrefix(sym, p.prefix) {
			return p.pkg, true
		}
	}
	return "", false
}

// packageToKconfigSymbol translates a Buildroot package name into its canonical
// BR2_PACKAGE_<UPPER> Kconfig symbol.
func packageToKconfigSymbol(pkgName string) string {
	// Skip core toolchain/skeleton packages whose options govern the whole build.
	switch pkgName {
	case "", "skeleton", "host-skeleton", "skeleton-init-common", "skeleton-init-systemd",
		"toolchain", "toolchain-buildroot", "glibc", "gcc-final", "host-gcc-initial",
		"host-gcc-final", "host-binutils", "linux-headers", "host-ccache", "host-fakedate":
		return ""
	}
	var b strings.Builder
	b.WriteString("BR2_PACKAGE_")
	for _, r := range pkgName {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r - ('a' - 'A'))
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '+':
			b.WriteString("_")
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

// parseConfigLineSymbol extracts the BR2_* Kconfig symbol name from an active
// assignment or "# BR2_... is not set" line.
func parseConfigLineSymbol(trimmed string) (string, bool) {
	// Match "# BR2_FOO is not set" lines.
	if strings.HasPrefix(trimmed, "# ") && strings.HasSuffix(trimmed, " is not set") {
		sym := strings.TrimSuffix(strings.TrimPrefix(trimmed, "# "), " is not set")
		if strings.HasPrefix(sym, "BR2_") && !strings.ContainsAny(sym, " \t=") {
			return sym, true
		}
		return "", false
	}

	// Match active "BR2_FOO=..." assignment lines.
	if strings.HasPrefix(trimmed, "BR2_") {
		sym, _, found := strings.Cut(trimmed, "=")
		if found && !strings.ContainsAny(sym, " \t") {
			return sym, true
		}
	}
	return "", false
}

// isDisabledStandalonePackageLine reports whether trimmed is an unset
// "# BR2_PACKAGE_<PKG> is not set" toggle for a non-global package (such as a
// package removed from the graph) so removing an unrelated package does not
// perturb GlobalConfigDigest.
func isDisabledStandalonePackageLine(trimmed, sym string) bool {
	if !strings.HasPrefix(trimmed, "# ") || !strings.HasSuffix(trimmed, " is not set") {
		return false
	}
	if !strings.HasPrefix(sym, "BR2_PACKAGE_") {
		return false
	}
	if strings.HasPrefix(sym, "BR2_PACKAGE_HAS_") ||
		strings.HasPrefix(sym, "BR2_PACKAGE_PROVIDES_") ||
		strings.HasPrefix(sym, "BR2_PACKAGE_SKELETON") ||
		strings.HasPrefix(sym, "BR2_PACKAGE_HOST_GO_") ||
		strings.HasPrefix(sym, "BR2_PACKAGE_HOST_TOOLCHAIN") {
		return false
	}
	return true
}

// hashConfigLines computes a deterministic SHA-256 hex digest over sorted lines.
func hashConfigLines(lines []string) string {
	h := sha256.New()
	for _, line := range lines {
		_, _ = h.Write([]byte(line + "\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}
