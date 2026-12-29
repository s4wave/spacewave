// Package core_backup implements automatic home-folder classification,
// Google Drive durability receipt probing, and immutable Mac backup snapshot
// creation.
package core_backup

import "github.com/pkg/errors"

// ErrHomeDirRequired is returned when a backup or classification call omits
// the home directory path.
var ErrHomeDirRequired = errors.New("backup: home directory path is required")
