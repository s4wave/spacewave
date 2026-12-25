package os_devimage

import (
	"context"
	"os"
	"testing"

	"github.com/sirupsen/logrus"
)

// TestAssembleImage builds the real image from its lock, for a check by hand. It
// downloads some 700 MB, so it runs only when DEVIMAGE_TOOLS names the tools
// directory and DEVIMAGE_OUT an empty directory for the root.
func TestAssembleImage(t *testing.T) {
	tools, out := os.Getenv("DEVIMAGE_TOOLS"), os.Getenv("DEVIMAGE_OUT")
	if tools == "" || out == "" {
		t.Skip("set DEVIMAGE_TOOLS and DEVIMAGE_OUT to build the image")
	}
	lock, err := DefaultLock()
	if err != nil {
		t.Fatal(err)
	}
	log := logrus.New()
	log.SetLevel(logrus.DebugLevel)
	if err := Assemble(context.Background(), logrus.NewEntry(log), lock, NewFetcher(), os.DirFS(tools), out, t.TempDir()); err != nil {
		t.Fatal(err)
	}
}
