package os_container

import "testing"

// TestValidateSandboxCgroupPath verifies a sandbox may name only a cgroup below
// the sandboxes' own parent.
func TestValidateSandboxCgroupPath(t *testing.T) {
	for path, ok := range map[string]bool{
		"":                                  true,
		DefaultCgroupParent + "/team":       true,
		DefaultCgroupParent + "/team/a":     true,
		DefaultCgroupParent:                 false,
		DefaultCgroupParent + "/":           false,
		DefaultCgroupParent + "/../system":  false,
		DefaultCgroupParent + "-other/team": false,
		"/sys/fs/cgroup/system.slice":       false,
		"spacewave-sandbox/team":            false,
		"/":                                 false,
	} {
		if err := ValidateSandboxCgroupPath(path); (err == nil) != ok {
			t.Errorf("ValidateSandboxCgroupPath(%q) = %v, want ok %v", path, err, ok)
		}
	}
}
