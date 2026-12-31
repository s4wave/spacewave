// Package s4wave_paper stores printers and scanners as Space objects and uses
// each through the best of the Devices that reach it.
//
// A Printer or Scanner is a machine, and a Connection links it to one Device.
// See paper.proto for the graph.
package s4wave_paper

import (
	"context"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
)

// NewPrinterBlock constructs a new Printer block.
func NewPrinterBlock() block.Block {
	return &Printer{}
}

// NewScannerBlock constructs a new Scanner block.
func NewScannerBlock() block.Block {
	return &Scanner{}
}

// NewConnectionBlock constructs a new Connection block.
func NewConnectionBlock() block.Block {
	return &Connection{}
}

// Validate requires the name.
func (p *Printer) Validate() error {
	return validateName(p.GetName())
}

// WorldTitle returns the name, which object browsers show for the object.
func (p *Printer) WorldTitle() string {
	return p.GetName()
}

// Validate requires the name.
func (s *Scanner) Validate() error {
	return validateName(s.GetName())
}

// WorldTitle returns the name, which object browsers show for the object.
func (s *Scanner) WorldTitle() string {
	return s.GetName()
}

// Validate requires both ends and the ID the Device knows the machine by.
func (c *Connection) Validate() error {
	switch {
	case c.GetDeviceObjectKey() == "":
		return errors.New("connection Device key is required")
	case c.GetMachineObjectKey() == "":
		return errors.New("connection machine key is required")
	case c.GetEquipmentId() == "":
		return errors.New("connection equipment ID is required")
	default:
		return nil
	}
}

// MachineKey returns the object key for a machine whose object type has the
// prefix kind, such as "printer". Everyone who adds the machine derives the
// same key from its UUID, so a Space has it once.
func MachineKey(kind, uuid string) string {
	return kind + "/" + uuid
}

// ReadPrinterUUID reads the UUID of the Printer at key.
func ReadPrinterUUID(ctx context.Context, ws world.WorldState, key string) (string, error) {
	printer, err := world.LookupObjectBody[Printer](ctx, ws, key)
	return printer.GetUuid(), err
}

// ReadScannerUUID reads the UUID of the Scanner at key.
func ReadScannerUUID(ctx context.Context, ws world.WorldState, key string) (string, error) {
	scanner, err := world.LookupObjectBody[Scanner](ctx, ws, key)
	return scanner.GetUuid(), err
}

// validateName requires a name to show.
func validateName(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("name is required")
	}
	return nil
}

// _ is a type assertion.
var (
	_ block.Block       = (*Printer)(nil)
	_ block.Block       = (*Scanner)(nil)
	_ block.Block       = (*Connection)(nil)
	_ world.RefRecord   = (*Connection)(nil)
	_ world.TitledBlock = (*Printer)(nil)
	_ world.TitledBlock = (*Scanner)(nil)
)
