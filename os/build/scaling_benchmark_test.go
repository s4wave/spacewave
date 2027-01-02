package os_build_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	os_build "github.com/s4wave/spacewave/os/build"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
)

// BenchmarkFilterBuildrootConfigForPackage filters a config with ten options
// for each of n packages.
func BenchmarkFilterBuildrootConfigForPackage(b *testing.B) {
	for _, n := range []int{300, 3000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			// Describe n independent packages and their options.
			graph := &os_build_showinfo.PackageGraph{Nodes: make(map[string]*os_build_showinfo.PackageNode, n)}
			var config strings.Builder
			for i := range n {
				name := "pkg" + strconv.Itoa(i)
				graph.Order = append(graph.Order, name)
				graph.Nodes[name] = &os_build_showinfo.PackageNode{Name: name, Type: "target"}
				for j := range 10 {
					fmt.Fprintf(&config, "BR2_PACKAGE_PKG%d_OPTION_%d=y\n", i, j)
				}
			}
			raw := []byte(config.String())

			// Filter the config for one package.
			for b.Loop() {
				if got := os_build.FilterBuildrootConfigForPackage(raw, graph, "pkg7"); len(got) == 0 {
					b.Fatal("empty config")
				}
			}
		})
	}
}

// BenchmarkVerifyQEMUBootConsole boots a stand-in for QEMU that writes n bytes
// of kernel messages before it exits.
func BenchmarkVerifyQEMUBootConsole(b *testing.B) {
	for _, n := range []int{1 << 20, 10 << 20} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			// Write the stand-in and its image files.
			dir := b.TempDir()
			script := "#!/bin/sh\necho 'Linux version 7.3.9'\nyes '[    1.000000] usb 1-1: new device' | head -c " +
				strconv.Itoa(n) + "\necho SPACEWAVE_BOARD_QEMU_USERSPACE_OK\n"
			paths := map[string]string{}
			for _, name := range []string{"qemu", "kernel", "initrd"} {
				paths[name] = filepath.Join(dir, name)
				if err := os.WriteFile(paths[name], []byte(script), 0o755); err != nil {
					b.Fatal(err)
				}
			}

			// Verify the boot.
			for b.Loop() {
				_, err := os_build.VerifyQEMUBoot(b.Context(), &os_build.QEMUBootSpec{
					QEMUBinary: paths["qemu"], KernelPath: paths["kernel"], InitrdPath: paths["initrd"], DisableVirtioDisk: true,
				})
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
