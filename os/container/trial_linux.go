//go:build linux

package os_container

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"time"

	unixfs_tar "github.com/s4wave/spacewave/db/unixfs/tar"
)

// RunNamespaceTrial builds a tar-backed rootfs cursor containing busyboxPath
// and /etc/container-id, mounts it over s4fs, executes a command inside
// isolated CLONE_NEWNS|CLONE_NEWPID|CLONE_NEWUTS namespaces, and verifies PID 1
// isolation and file reads without any Docker daemon.
func RunNamespaceTrial(ctx context.Context, mountDir, busyboxPath string) error {
	// Read static busybox into an in-memory tar cursor simulating an OCI layer.
	bbBytes, err := os.ReadFile(busyboxPath)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, dir := range []string{"bin/", "etc/"} {
		if err := tw.WriteHeader(&tar.Header{
			Name:     dir,
			Typeflag: tar.TypeDir,
			Mode:     0o755,
			ModTime:  time.Unix(1700000000, 0),
		}); err != nil {
			return err
		}
	}
	files := []struct {
		name string
		mode int64
		body []byte
	}{
		{name: "bin/busybox", mode: 0o755, body: bbBytes},
		{name: "etc/container-id", mode: 0o644, body: []byte("spacewave-s4fs-oci-container\n")},
	}
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name:     f.name,
			Typeflag: tar.TypeReg,
			Mode:     f.mode,
			Size:     int64(len(f.body)),
			ModTime:  time.Unix(1700000000, 0),
		}); err != nil {
			return err
		}
		if _, err := tw.Write(f.body); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}

	// Open the tar cursor and prepare the trial ContainerSpec.
	raw := buf.Bytes()
	cursor, err := unixfs_tar.NewTarFSCursor(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return err
	}
	spec := &ContainerSpec{
		Name:       "s4fs-trial",
		Image:      "oci://local/trial",
		Entrypoint: []string{"/bin/busybox", "sh", "-c"},
		Args:       []string{"echo PID=$$; /bin/busybox cat /etc/container-id"},
	}

	// Execute inside isolated namespaces and verify PID 1 and rootfs contents.
	out, err := RunInNamespace(ctx, spec, cursor, mountDir)
	if err != nil {
		return errors.New("container trial failed: " + err.Error() + " output=" + out)
	}
	if !strings.Contains(out, "PID=1") || !strings.Contains(out, "spacewave-s4fs-oci-container") {
		return errors.New("container trial unexpected output: " + out)
	}
	println("CONTAINER_S4FS_PASS output=" + strings.TrimSpace(strings.ReplaceAll(out, "\n", " ")))
	return nil
}
