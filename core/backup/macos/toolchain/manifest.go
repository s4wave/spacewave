package backup_macos_toolchain

import backup_macos "github.com/s4wave/spacewave/core/backup/macos"

// Manifest holds the declarative language toolchain snapshot for a Mac.
type Manifest struct {
	// Records lists every probed toolchain in deterministic order.
	Records []Record
	// Warnings lists missing toolchains or partial probe failures.
	Warnings []backup_macos.Warning
}
