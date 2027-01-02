//go:build !js

package spacewave_cli

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/manifoldco/promptui"
	"github.com/pkg/errors"
	s4wave_space_core "github.com/s4wave/spacewave/core/space"
	"golang.org/x/term"
	"sigs.k8s.io/yaml"
)

const (
	// s4waveConfigFilename is the Spacewave workspace config file walked up from cwd.
	s4waveConfigFilename = ".s4wave"
	// gladosConfigFilename is the GLaDOS workspace config file walked up from cwd.
	gladosConfigFilename = ".glados"
)

// workspaceSpaceConfig holds the subset of fields read from .s4wave or .glados.
type workspaceSpaceConfig struct {
	// Space is the default Space ID or display name for CLI commands.
	Space string `json:"space"`
}

// isInteractiveTerminal reports whether stdin and stderr are attached to a TTY.
func isInteractiveTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))
}

// rootSpaceFromContext returns the explicit top-level --space flag value from
// an ancestor CLI context in c's lineage, or "" when unset.
func rootSpaceFromContext(c *cli.Context) string {
	// Walk ancestor contexts (skipping lineage[0], the leaf subcommand itself)
	// so the root app's --space flag is found without picking up subcommand EnvVars.
	if c == nil {
		return ""
	}
	lineage := c.Lineage()
	for i := len(lineage) - 1; i >= 1; i-- {
		if lineage[i] == nil {
			continue
		}
		if v := strings.TrimSpace(lineage[i].String("space")); v != "" {
			return v
		}
	}
	return ""
}

// resolveDefaultSpace resolves the effective Space argument using the
// precedence chain: .s4wave -> .glados -> SPACEWAVE_SPACE -> CLI --space flag,
// with later entries overriding earlier ones.
func resolveDefaultSpace(flagValue string) string {
	return resolveDefaultSpaceWithRoot(flagValue, "")
}

// resolveDefaultSpaceWithRoot applies the precedence chain:
// .s4wave -> .glados -> SPACEWAVE_SPACE -> top-level --space -> subcommand --space.
func resolveDefaultSpaceWithRoot(subcommandValue, rootValue string) string {
	// Prefer an explicit subcommand --space over root --space and env.
	sub := strings.TrimSpace(subcommandValue)
	root := strings.TrimSpace(rootValue)
	env := strings.TrimSpace(os.Getenv("SPACEWAVE_SPACE"))
	if sub != "" && sub != env {
		return sub
	}
	if root != "" {
		return root
	}
	if sub != "" {
		return sub
	}
	if env != "" {
		return env
	}

	// Fall back to workspace config files walked up from the current directory.
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return defaultSpaceFromDir(cwd)
}

// defaultSpaceFromDir resolves the default Space from workspace files starting
// at startDir and walking upward: .s4wave first, overridden by .glados.
func defaultSpaceFromDir(startDir string) string {
	// Read .s4wave first, then allow .glados to override it.
	space := readSpaceFromNearestFile(startDir, s4waveConfigFilename)
	if gladosSpace := readSpaceFromNearestFile(startDir, gladosConfigFilename); gladosSpace != "" {
		space = gladosSpace
	}
	return space
}

// readSpaceFromNearestFile walks upward from startDir for filename and returns
// its trimmed "space" field, or "" when absent or unreadable.
func readSpaceFromNearestFile(startDir, filename string) string {
	// Walk from startDir to the filesystem root.
	dir := filepath.Clean(startDir)
	for {
		candidate := filepath.Join(dir, filename)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			if space := parseSpaceConfigFile(candidate); space != "" {
				return space
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// parseSpaceConfigFile reads a YAML workspace config file and extracts space.
func parseSpaceConfigFile(path string) string {
	// Read bounded config files only so binary .s4wave volumes are never parsed.
	const maxConfigBytes = 64 * 1024
	info, err := os.Stat(path)
	if err != nil || info.Size() > maxConfigBytes {
		return ""
	}
	data, err := os.ReadFile(path) //nolint:gosec // workspace config path discovered by walking up from cwd
	if err != nil {
		return ""
	}
	var cfg workspaceSpaceConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return ""
	}
	return strings.TrimSpace(cfg.Space)
}

// pickSpaceInteractively prompts the operator on a TTY to select one Space.
func pickSpaceInteractively(spaces []*s4wave_space_core.SpaceSoListEntry) (string, error) {
	// Sort entries by display name, then ID, for predictable selection order.
	sorted := slices.Clone(spaces)
	slices.SortFunc(sorted, func(a, b *s4wave_space_core.SpaceSoListEntry) int {
		na := strings.ToLower(strings.TrimSpace(a.GetSpaceMeta().GetName()))
		nb := strings.ToLower(strings.TrimSpace(b.GetSpaceMeta().GetName()))
		if c := strings.Compare(na, nb); c != 0 {
			return c
		}
		return strings.Compare(
			a.GetEntry().GetRef().GetProviderResourceRef().GetId(),
			b.GetEntry().GetRef().GetProviderResourceRef().GetId(),
		)
	})

	// Format each Space with its display name and ID for promptui.
	items := make([]string, len(sorted))
	for i, sp := range sorted {
		id := sp.GetEntry().GetRef().GetProviderResourceRef().GetId()
		if name := strings.TrimSpace(sp.GetSpaceMeta().GetName()); name != "" {
			items[i] = fmt.Sprintf("%s (%s)", name, id)
		} else {
			items[i] = id
		}
	}

	// Run the interactive selector on stderr/stdin.
	idx, err := chooseItem("Space", items)
	if err != nil {
		return "", err
	}
	return sorted[idx].GetEntry().GetRef().GetProviderResourceRef().GetId(), nil
}

// chooseItem asks the person at the terminal to select one of items, each a
// noun such as "Space", and returns its index. Without a terminal the error
// lists the choices.
func chooseItem(noun string, items []string) (int, error) {
	if !isInteractiveTerminal() {
		return 0, errors.Errorf("name one %s of: %s", noun, strings.Join(items, ", "))
	}
	idx, _, err := (&promptui.Select{
		Label:  "Select a " + noun,
		Items:  items,
		Size:   min(len(items), 12),
		Stdout: os.Stderr,
	}).Run()
	return idx, errors.Wrapf(err, "select a %s", noun)
}
