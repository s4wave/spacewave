package os_workspace

import "github.com/s4wave/spacewave/db/world"

// WorldTitle returns the OS Config's name, which object browsers show in
// place of its key.
func (w *SkiffOSWorkspace) WorldTitle() string {
	return w.GetName()
}

// _ is a type assertion
var _ world.TitledBlock = (*SkiffOSWorkspace)(nil)
