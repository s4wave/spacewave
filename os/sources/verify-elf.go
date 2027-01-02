package os_sources

import (
	"bytes"
	"debug/elf"
	"io"
	"path"
	"strings"

	"github.com/pkg/errors"
)

// ELFInspection summarizes the architecture, dynamic-linker ABI, and kernel
// module metadata extracted from an ELF binary or relocatable object.
type ELFInspection struct {
	// Arch is the canonical architecture mapped from ELF e_machine.
	Arch Arch
	// Machine is the raw ELF e_machine constant.
	Machine elf.Machine
	// ABI is the userspace ABI inferred from PT_INTERP or static linkage.
	ABI UserspaceABI
	// Interpreter is the raw PT_INTERP path when dynamically linked.
	Interpreter string
	// IsKernelModule is true for relocatable .ko ELF objects with .modinfo.
	IsKernelModule bool
	// Vermagic is the kernel release prefix extracted from .modinfo vermagic=.
	Vermagic string
}

// InspectELFBytes parses an ELF header, program headers (PT_INTERP), and
// optional .modinfo section from raw bytes.
func InspectELFBytes(data []byte) (*ELFInspection, error) {
	// Require at least the 4-byte ELF magic header before parsing.
	if len(data) < 4 || !bytes.Equal(data[:4], []byte{0x7f, 'E', 'L', 'F'}) {
		return nil, errors.New("not an ELF binary")
	}
	return InspectELF(bytes.NewReader(data))
}

// maxELFInterpreterBytes bounds the PT_INTERP path read from an ELF file. It is
// Linux PATH_MAX, the longest interpreter path the kernel accepts.
const maxELFInterpreterBytes = 4096

// InspectELF reads the same facts as InspectELFBytes from the parts of r that
// hold them, so the size of the binary does not matter.
func InspectELF(r io.ReaderAt) (*ELFInspection, error) {
	// Parse the ELF header and its program and section tables.
	ef, err := elf.NewFile(r)
	if err != nil {
		return nil, errors.Wrap(err, "parse ELF header")
	}
	defer ef.Close() //nolint:errcheck

	// Map e_machine to canonical Arch and reject unknown machine architectures.
	arch, ok := elfMachineToArch(ef.Machine)
	if !ok {
		return nil, errors.Wrapf(ErrArchMismatch, "unsupported ELF machine %s", ef.Machine.String())
	}
	res := &ELFInspection{
		Arch:    arch,
		Machine: ef.Machine,
		ABI:     ABIStatic,
	}

	// Inspect PT_INTERP to determine glibc vs musl userspace ABI.
	for _, prog := range ef.Progs {
		if prog.Type != elf.PT_INTERP {
			continue
		}
		raw, rErr := io.ReadAll(io.LimitReader(prog.Open(), maxELFInterpreterBytes))
		if rErr != nil {
			continue
		}
		interp := strings.TrimRight(string(raw), "\x00\n\r ")
		res.Interpreter = interp
		res.ABI = classifyInterpreterABI(interp)
		break
	}

	// Extract .modinfo vermagic when inspecting a Linux kernel module (.ko).
	if sec := ef.Section(".modinfo"); sec != nil {
		res.IsKernelModule = true
		if raw, sErr := sec.Data(); sErr == nil {
			res.Vermagic = parseModinfoVermagic(raw)
		}
	}
	return res, nil
}

// VerifyELFMatchesTarget checks that an ELF binary matches the expected target
// architecture and userspace ABI, failing closed on any mismatch.
func VerifyELFMatchesTarget(filePath string, data []byte, wantArch Arch, wantABI UserspaceABI) (*ELFInspection, error) {
	// Parse the ELF binary and verify e_machine against wantArch.
	info, err := InspectELFBytes(data)
	if err != nil {
		return nil, err
	}
	if wantArch != "" && info.Arch != wantArch {
		return info, errors.Wrapf(ErrArchMismatch, "ELF %s has arch %s, want %s", filePath, info.Arch, wantArch)
	}

	// Reject dynamically linked userspace binaries whose PT_INTERP ABI mismatches.
	if !info.IsKernelModule && wantABI != "" && wantABI != ABIStatic {
		if info.ABI != ABIStatic && info.ABI != wantABI {
			return info, errors.Wrapf(ErrABIMismatch, "ELF %s uses %s (%s), want %s", filePath, info.ABI, info.Interpreter, wantABI)
		}
	}
	return info, nil
}

// ParseKernelConfig parses a Linux .config or /boot/config-* file into a map
// of CONFIG_* keys to their values ("y", "m", quoted string, or numeric value).
func ParseKernelConfig(raw []byte) map[string]string {
	// Scan line by line keeping explicit CONFIG_* assignments.
	cfg := make(map[string]string)
	for rawLine := range bytes.Lines(raw) {
		line := string(bytes.TrimSpace(rawLine))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if !strings.HasPrefix(k, "CONFIG_") {
			continue
		}
		cfg[k] = strings.TrimSpace(v)
	}
	return cfg
}

// DetectKernelReleaseFromPath extracts the kernel release string from standard
// Debian (/boot/vmlinuz-<rel>, /boot/config-<rel>), Buildroot/SkiffOS, Gentoo,
// or Arch (/usr/lib/modules/<rel>/vmlinuz, /lib/modules/<rel>/...) paths.
func DetectKernelReleaseFromPath(relPath string) string {
	// Normalize path and inspect /lib/modules/<rel> or /usr/lib/modules/<rel>.
	clean := strings.TrimPrefix(path.Clean("/"+relPath), "/")
	for _, prefix := range []string{"lib/modules/", "usr/lib/modules/"} {
		if rest, ok := strings.CutPrefix(clean, prefix); ok {
			rel, _, _ := strings.Cut(rest, "/")
			if rel != "" {
				return rel
			}
		}
	}

	// Inspect /boot/vmlinuz-<rel> and /boot/config-<rel> names.
	base := path.Base(clean)
	for _, prefix := range []string{"vmlinuz-", "config-", "System.map-"} {
		if rel, ok := strings.CutPrefix(base, prefix); ok && rel != "" {
			return rel
		}
	}
	return ""
}

// DetectModuleNameFromPath returns the normalized driver name if relPath is a
// Linux kernel module (.ko, .ko.zst, .ko.xz, .ko.gz) under a modules tree.
func DetectModuleNameFromPath(relPath string) (string, bool) {
	// Accept only kernel module paths under lib/modules or usr/lib/modules.
	clean := strings.TrimPrefix(path.Clean("/"+relPath), "/")
	if !strings.HasPrefix(clean, "lib/modules/") && !strings.HasPrefix(clean, "usr/lib/modules/") {
		return "", false
	}
	base := path.Base(clean)
	for _, suffix := range []string{".ko", ".ko.zst", ".ko.xz", ".ko.gz"} {
		if strings.HasSuffix(base, suffix) {
			return normalizeDriverName(base), true
		}
	}
	return "", false
}

// elfMachineToArch maps ELF e_machine values to canonical Arch constants.
func elfMachineToArch(m elf.Machine) (Arch, bool) {
	switch m {
	case elf.EM_X86_64:
		return ArchAMD64, true
	case elf.EM_AARCH64:
		return ArchARM64, true
	case elf.EM_RISCV:
		return ArchRISCV64, true
	case elf.EM_ARM:
		return ArchARMHF, true
	default:
		return "", false
	}
}

// classifyInterpreterABI maps ELF PT_INTERP paths to glibc or musl ABI.
func classifyInterpreterABI(interp string) UserspaceABI {
	// Match musl and glibc dynamic loader path names.
	lower := strings.ToLower(interp)
	if strings.Contains(lower, "ld-musl") {
		return ABIMusl
	}
	if strings.Contains(lower, "ld-linux") || strings.Contains(lower, "ld.so") {
		return ABIGlibc
	}
	return ABIStatic
}

// parseModinfoVermagic reads NUL-separated key=value entries from a Linux .ko
// .modinfo section and returns the kernel release prefix from vermagic=.
func parseModinfoVermagic(raw []byte) string {
	// Split NUL-delimited modinfo records and extract the first token of vermagic.
	for entry := range bytes.SplitSeq(raw, []byte{0}) {
		s := string(entry)
		if val, ok := strings.CutPrefix(s, "vermagic="); ok {
			fields := strings.Fields(val)
			if len(fields) > 0 {
				return fields[0]
			}
		}
	}
	return ""
}
