//go:build js

package bldr_project_validate_check

import (
	"context"
	"io/fs"

	"github.com/pkg/errors"
	bldr_project "github.com/s4wave/spacewave/bldr/project"
	validate "github.com/s4wave/spacewave/bldr/project/validate"
)

// Validate is unavailable in the browser, which cannot evaluate bldr.star.
func Validate(ctx context.Context, fsys fs.FS) (*validate.Validation, error) {
	return nil, errors.New("plugin validation requires the native app")
}

// ValidateProject is unavailable until the browser can evaluate bldr.star.
func ValidateProject(ctx context.Context, fsys fs.FS) (*bldr_project.ProjectConfig, *validate.Validation, error) {
	return nil, nil, errors.New("plugin validation requires the native app")
}
