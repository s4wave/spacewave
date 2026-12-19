package os_sources

import (
	"maps"
	"slices"

	"github.com/pkg/errors"
)

// DraftState holds one provider's editable draft settings so switching
// providers preserves the old draft without destructive loss.
type DraftState struct {
	// Provider identifies which system source owns this draft.
	Provider ProviderKind
	// Settings holds provider-specific configuration keys (for example, BR2_*
	// options, Debian package pins, Gentoo USE flags, or Arch package names).
	Settings map[string]string
	// KernelConfigMode records whether Linux Kconfig is editable in this draft.
	KernelConfigMode KernelConfigMode
}

// SwitchProvider switches from current to nextProvider while preserving the old
// draft verbatim and listing every setting that cannot carry over. It never
// silently translates distribution-specific flags (for example, BR2_* to USE
// flags or Debian packages).
func SwitchProvider(
	current *DraftState,
	nextProvider ProviderKind,
	nextSettings map[string]string,
	nextKernelMode KernelConfigMode,
) (*SwitchResult, error) {
	// Validate current and target provider kinds.
	if current == nil || !current.Provider.Valid() {
		return nil, errors.Wrap(ErrInvalidPin, "current draft with valid provider is required")
	}
	if !nextProvider.Valid() {
		return nil, errors.Wrapf(ErrInvalidPin, "invalid target provider %q", nextProvider)
	}

	// Clone the previous draft verbatim so switching back loses nothing.
	preserved := &DraftState{
		Provider:         current.Provider,
		Settings:         maps.Clone(current.Settings),
		KernelConfigMode: current.KernelConfigMode,
	}
	active := &DraftState{
		Provider:         nextProvider,
		Settings:         maps.Clone(nextSettings),
		KernelConfigMode: nextKernelMode,
	}
	if active.Settings == nil {
		active.Settings = make(map[string]string)
	}

	// List every setting from the previous provider that cannot carry over.
	var uncarried []UncarriedSetting
	if current.Provider != nextProvider {
		keys := slices.Sorted(maps.Keys(current.Settings))
		for _, k := range keys {
			uncarried = append(uncarried, UncarriedSetting{
				Key:    k,
				Value:  current.Settings[k],
				Reason: "provider-specific setting from " + string(current.Provider) + " is not silently translated to " + string(nextProvider),
			})
		}
	}
	return &SwitchResult{
		PreservedPrevious: preserved,
		Active:            active,
		Uncarried:         uncarried,
	}, nil
}
