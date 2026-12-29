package folder

import "github.com/pkg/errors"

// ErrForbiddenFolder is returned when a linked folder targets or lies inside
// the Spacewave state directory (such as ~/.spacewave/).
var ErrForbiddenFolder = errors.New("folder cannot be or lie inside the spacewave state directory")
