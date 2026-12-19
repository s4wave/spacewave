package os_sources_skiffos

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strings"

	"github.com/pkg/errors"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// ComposedLayers holds the deterministic result of composing ordered SkiffOS
// layers bottom-to-top, together with per-symbol and per-overlay provenance.
type ComposedLayers struct {
	// BoardLayer names the winning board layer.
	BoardLayer string
	// BootProtocol is the effective board boot protocol.
	BootProtocol os_sources.BootProtocol
	// BuildrootConfig is the composed Buildroot defconfig bytes.
	BuildrootConfig []byte
	// BuildrootConfigDigest is the SHA-256 hex digest of BuildrootConfig.
	BuildrootConfigDigest string
	// LinuxConfig is the composed Linux kernel config bytes.
	LinuxConfig []byte
	// LinuxConfigDigest is the SHA-256 hex digest of LinuxConfig.
	LinuxConfigDigest string
	// OverlayFiles maps clean root-relative path to winning overlay bytes.
	OverlayFiles map[string][]byte
	// Provenance lists sorted per-symbol and per-overlay provenance records
	// tracing winning files and every shadowed lower-layer assignment.
	Provenance []os_sources.ConfigProvenance
}

// ComposeLayers applies ordered SkiffOS layers bottom-to-top, enforcing pinned
// revisions, rejecting duplicate layer names, and recording full override
// provenance for every BR2_* symbol, Linux CONFIG_* symbol, and overlay file.
func ComposeLayers(layers []LayerSpec) (*ComposedLayers, error) {
	// Require at least one pinned layer and reject duplicate names.
	if len(layers) == 0 {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "skiffos requires at least one ordered layer")
	}
	seenLayers := make(map[string]struct{}, len(layers))
	brValues := make(map[string]string)
	linuxValues := make(map[string]string)
	overlays := make(map[string][]byte)
	provMap := make(map[string]*os_sources.ConfigProvenance)
	boardLayer := ""
	bootProto := os_sources.BootProtocol("")

	// Apply each layer in bottom-to-top priority order so later layers override earlier ones.
	for _, layer := range layers {
		name := strings.TrimSpace(layer.Name)
		if name == "" || strings.TrimSpace(layer.Revision) == "" {
			return nil, errors.Wrapf(os_sources.ErrInvalidPin, "skiffos layer %q requires name and pinned revision", layer.Name)
		}
		if _, dup := seenLayers[name]; dup {
			return nil, errors.Wrapf(os_sources.ErrDuplicateOwner, "duplicate skiffos layer %q", name)
		}
		seenLayers[name] = struct{}{}
		if layer.IsBoardLayer {
			boardLayer = name
			if layer.BootProtocol != "" {
				bootProto = layer.BootProtocol
			}
		}
		applyConfigFragments(name, layer.BuildrootFragments, brValues, provMap)
		applyConfigFragments(name, layer.KernelFragments, linuxValues, provMap)
		applyOverlayFiles(name, layer.OverlayFiles, overlays, provMap)
	}

	// Render deterministic composed Buildroot and Linux configs and sort provenance.
	brRaw := renderSortedConfig(brValues)
	linuxRaw := renderSortedConfig(linuxValues)
	brSum := sha256.Sum256(brRaw)
	linuxSum := sha256.Sum256(linuxRaw)
	prov := make([]os_sources.ConfigProvenance, 0, len(provMap))
	for _, p := range provMap {
		prov = append(prov, *p)
	}
	slices.SortFunc(prov, func(a, b os_sources.ConfigProvenance) int {
		return cmp.Compare(a.Key, b.Key)
	})
	return &ComposedLayers{
		BoardLayer:            boardLayer,
		BootProtocol:          bootProto,
		BuildrootConfig:       brRaw,
		BuildrootConfigDigest: hex.EncodeToString(brSum[:]),
		LinuxConfig:           linuxRaw,
		LinuxConfigDigest:     hex.EncodeToString(linuxSum[:]),
		OverlayFiles:          overlays,
		Provenance:            prov,
	}, nil
}

// applyConfigFragments parses sorted fragment files in layer and records
// effective values plus any shadowed lower-layer assignments in provMap.
func applyConfigFragments(
	layerName string,
	fragments map[string][]byte,
	dst map[string]string,
	provMap map[string]*os_sources.ConfigProvenance,
) {
	// Process fragment files in sorted filename order for determinism.
	for _, file := range slices.Sorted(maps.Keys(fragments)) {
		scanner := bufio.NewScanner(bytes.NewReader(fragments[file]))
		for scanner.Scan() {
			k, v, ok := parseConfigLine(scanner.Text())
			if !ok {
				continue
			}
			dst[k] = v
			recordProvenance(provMap, k, v, layerName, file)
		}
	}
}

// applyOverlayFiles applies sorted overlay files from layer and tracks
// overridden files in provMap using their SHA-256 digests.
func applyOverlayFiles(
	layerName string,
	files map[string][]byte,
	dst map[string][]byte,
	provMap map[string]*os_sources.ConfigProvenance,
) {
	// Record every overlay file digest in deterministic path order.
	for _, rel := range slices.Sorted(maps.Keys(files)) {
		clean := strings.TrimPrefix(strings.TrimSpace(rel), "/")
		if clean == "" {
			continue
		}
		data := slices.Clone(files[rel])
		dst[clean] = data
		sum := sha256.Sum256(data)
		recordProvenance(provMap, "overlay:"+clean, hex.EncodeToString(sum[:]), layerName, rel)
	}
}

// recordProvenance updates provMap[key] moving any prior winner into Shadowed.
func recordProvenance(
	provMap map[string]*os_sources.ConfigProvenance,
	key, value, layerName, file string,
) {
	// Push the previous winner onto Shadowed when an upper layer overrides key.
	if prev, exists := provMap[key]; exists {
		prev.Shadowed = append(prev.Shadowed, os_sources.ShadowedAssignment{
			Layer: prev.WinningLayer,
			File:  prev.WinningFile,
			Value: prev.EffectiveValue,
		})
		prev.EffectiveValue = value
		prev.WinningLayer = layerName
		prev.WinningFile = file
		return
	}
	provMap[key] = &os_sources.ConfigProvenance{
		Key:            key,
		EffectiveValue: value,
		WinningLayer:   layerName,
		WinningFile:    file,
	}
}

// parseConfigLine extracts active KEY=VALUE or explicit "# KEY is not set" lines.
func parseConfigLine(line string) (string, string, bool) {
	// Handle Kconfig explicit disable syntax ("# CONFIG_X is not set").
	s := strings.TrimSpace(line)
	if s == "" {
		return "", "", false
	}
	if strings.HasPrefix(s, "# ") && strings.HasSuffix(s, " is not set") {
		sym := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(s, "# "), " is not set"))
		if sym != "" {
			return sym, "n", true
		}
	}
	if strings.HasPrefix(s, "#") {
		return "", "", false
	}
	k, v, ok := strings.Cut(s, "=")
	if !ok {
		return "", "", false
	}
	return strings.TrimSpace(k), strings.TrimSpace(v), true
}

// renderSortedConfig serializes a config map deterministically sorted by key.
func renderSortedConfig(m map[string]string) []byte {
	// Emit explicit "# KEY is not set" for "n" and "KEY=VALUE" otherwise.
	var buf bytes.Buffer
	for _, k := range slices.Sorted(maps.Keys(m)) {
		v := m[k]
		if v == "n" {
			buf.WriteString("# " + k + " is not set\n")
		} else {
			buf.WriteString(k + "=" + v + "\n")
		}
	}
	return buf.Bytes()
}
