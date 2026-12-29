package backup_gitscan

import "context"

// GitRunner executes git commands inside a checkout directory and returns
// stdout bytes. Tests may inject a custom runner to verify bounded concurrency
// and per-repo timeouts deterministically.
type GitRunner interface {
	// Run invokes git with args inside dir and returns standard output.
	Run(ctx context.Context, dir string, args ...string) ([]byte, error)
}
