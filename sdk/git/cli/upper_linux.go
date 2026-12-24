package git_cli

import (
	"bufio"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/pkg/errors"
	"golang.org/x/sys/unix"
)

// overlayMount is the overlay mounted at the top of a checkout.
type overlayMount struct {
	// upper is the upper directory, as the process that mounted it named it.
	upper string
	// userXattr is whether the overlay keeps its marks in user attributes.
	userXattr bool
}

// overlayDir reads the upper directory of an overlay.
type overlayDir struct {
	// root is the upper directory.
	root *os.Root
	// xattr is the prefix of the attributes that hold the marks of the overlay.
	xattr string
}

// findUpper returns the upper directory of the overlay at the top of the
// checkout, or nil to compare every file. It returns nil too when this process
// cannot read the marks that say which directories the overlay hides.
func (c *command) findUpper() (upperLayer, error) {
	// Only whoever mounted the overlay knows what the layers below hold.
	name := c.vars[upperVar]
	if name == "" {
		return nil, nil
	}
	mount, err := findOverlayMount(c.co.root)
	if err != nil {
		return nil, err
	}

	// Locate the directory.
	if name == "auto" {
		if mount == nil {
			return nil, nil
		}
		name = mount.upper
	}
	info, err := os.Stat(name)
	if err != nil || !info.IsDir() {
		c.errorln("warning: cannot read the upper directory " + name + "; comparing every file")
		return nil, nil
	}

	// Choose the attributes that hold the marks.
	xattr := "trusted.overlay."
	switch {
	case mount != nil && mount.userXattr:
		xattr = "user.overlay."
	case !canReadTrusted():
		c.errorln("warning: cannot read the marks of the overlay; comparing every file")
		return nil, nil
	}
	root, err := os.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	return &overlayDir{root: root, xattr: xattr}, nil
}

// findOverlayMount returns the overlay mounted at a directory, or nil.
func findOverlayMount(dir string) (*overlayMount, error) {
	// Read the mount table. A later mount covers an earlier one.
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var found *overlayMount
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		if mount, ok := parseMount(lines.Text(), dir); ok {
			found = mount
		}
	}
	return found, errors.Wrap(lines.Err(), "read the mount table")
}

// parseMount parses a line of the mount table. It reports whether the line
// mounts something at dir, and returns the mount when it is an overlay.
func parseMount(line, dir string) (*overlayMount, bool) {
	// Split the line at the separator before the file system type.
	fields := strings.Fields(line)
	sep := slices.Index(fields, "-")
	if sep < 6 || len(fields) < sep+4 || unescapeMount(fields[4]) != dir {
		return nil, false
	}
	if fields[sep+1] != "overlay" {
		return nil, true
	}

	// Read the options of the overlay. A backslash escapes a comma in one.
	mount := &overlayMount{}
	options := strings.ReplaceAll(unescapeMount(fields[sep+3]), "\\,", "\x00")
	for opt := range strings.SplitSeq(options, ",") {
		opt = strings.ReplaceAll(opt, "\x00", ",")
		if upper, ok := strings.CutPrefix(opt, "upperdir="); ok {
			mount.upper = upper
		}
		if opt == "userxattr" {
			mount.userXattr = true
		}
	}
	return mount, true
}

// unescapeMount decodes the octal escapes of the mount table.
func unescapeMount(field string) string {
	var out strings.Builder
	for i := 0; i < len(field); i++ {
		if field[i] == '\\' && i+4 <= len(field) {
			if ch, err := strconv.ParseUint(field[i+1:i+4], 8, 8); err == nil {
				out.WriteByte(byte(ch))
				i += 3
				continue
			}
		}
		out.WriteByte(field[i])
	}
	return out.String()
}

// canReadTrusted reports whether this process can read trusted attributes,
// which takes CAP_SYS_ADMIN in the first user namespace. The kernel reports
// them as missing to any other process.
func canReadTrusted() bool {
	// Require the identity mapping of the first namespace.
	mapping, err := os.ReadFile("/proc/self/uid_map")
	if err != nil || strings.Join(strings.Fields(string(mapping)), " ") != "0 0 4294967295" {
		return false
	}

	// Require the capability.
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&header, &data[0]); err != nil {
		return false
	}
	return data[0].Effective&(1<<unix.CAP_SYS_ADMIN) != 0
}

// list returns the entries of a directory of the upper layer.
func (o *overlayDir) list(dir string) ([]upperEntry, error) {
	// Read the directory, which another process can remove meanwhile.
	if dir == "" {
		dir = "."
	}
	f, err := o.root.Open(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	infos, err := f.Readdir(-1)
	if err != nil {
		return nil, err
	}

	// Classify each entry.
	entries := make([]upperEntry, 0, len(infos))
	for _, info := range infos {
		kind, err := o.kind(filepath.Join(o.root.Name(), dir, info.Name()), info)
		if err != nil {
			return nil, err
		}
		entries = append(entries, upperEntry{name: info.Name(), kind: kind, file: isFile(info.Mode().Type())})
	}
	return entries, nil
}

// kind returns what an entry does to the layers below.
func (o *overlayDir) kind(name string, info os.FileInfo) (upperKind, error) {
	// A character device numbered zero hides the name below it.
	if !info.IsDir() {
		stat, ok := info.Sys().(*syscall.Stat_t)
		if ok && info.Mode()&os.ModeCharDevice != 0 && stat.Rdev == 0 {
			return upperWhiteout, nil
		}
		return upperFile, nil
	}

	// A moved directory still shows the one it was moved from.
	redirect, err := o.mark(name, "redirect")
	if err != nil || redirect != "" {
		return upperRedirect, err
	}
	opaque, err := o.mark(name, "opaque")
	if err != nil || opaque == "y" {
		return upperOpaque, err
	}
	return upperMerged, nil
}

// mark returns the value of a mark of the overlay, or an empty string.
func (o *overlayDir) mark(name, key string) (string, error) {
	// A redirect holds at most one path.
	value := make([]byte, unix.PathMax)
	n, err := unix.Lgetxattr(name, o.xattr+key, value)
	if errors.Is(err, unix.ENODATA) || errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTSUP) {
		return "", nil
	}
	if err != nil {
		return "", errors.Wrap(err, "read the overlay mark of "+name)
	}
	return string(value[:n]), nil
}

// close closes the upper directory.
func (o *overlayDir) close() {
	_ = o.root.Close()
}

// _ is a type assertion.
var _ upperLayer = (*overlayDir)(nil)
