package s4wave_apt

import (
	"testing"

	"github.com/s4wave/spacewave/db/world"
)

// TestAptWorldOpsRefusals pins that the apt operations refuse what the
// operation and the World decide as a *world.OpRefusedError.
func TestAptWorldOpsRefusals(t *testing.T) {
	// Prepare a World holding a repository and one built package.
	ctx, ws, packageKey := setupAptWorldWithBuiltPackage(t)
	repository := &AptRepository{
		State:         AptRepositoryState_AptRepositoryState_EMPTY,
		Distribution:  "stable",
		Components:    []string{"main"},
		Architectures: []string{"i386"},
	}

	// Publishing twice makes an illegal transition on the second try.
	if _, _, err := ws.ApplyWorldOp(ctx, NewAptPublishPackageOp(packageKey), ""); err != nil {
		t.Fatal(err)
	}
	refused := map[string]world.Operation{
		"republish":                NewAptPublishPackageOp(packageKey),
		"publish a missing object": NewAptPublishPackageOp("apt/repos/stable/packages/missing"),
		"publish a repository":     NewAptPublishPackageOp("apt/repos/stable"),
		"supersede without a key":  NewAptSupersedePackageOp(""),
		"recreate the repository":  NewCreateAptRepositoryOp("apt/repos/stable", repository),
		"add to a missing repo":    NewAddAptPackageOp("apt/repos/missing", "apt/repos/missing/packages/p", &AptPackage{}),
		"build spec without a key": NewAddAptBuildSpecOp("apt/repos/stable", "", &AptBuildSpec{}),
	}
	for name, op := range refused {
		_, _, err := ws.ApplyWorldOp(ctx, op, "")
		if !world.IsOpRefusedError(err) {
			t.Errorf("%s: err = %v, want *world.OpRefusedError", name, err)
		}
	}
}
