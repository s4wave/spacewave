package forge_lib_skiffos

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pkg/errors"
	forge_hostaccess "github.com/s4wave/spacewave/forge/hostaccess"
	"github.com/sirupsen/logrus"
)

// TestExecuteRefusesUnlistedCheckout checks that a build touches no checkout
// the Worker's operator has not listed.
func TestExecuteRefusesUnlistedCheckout(t *testing.T) {
	// Name a checkout beside the one the operator lists.
	root := t.TempDir()
	conf := &Config{SkiffDir: filepath.Join(root, "other"), Workspace: "build", Configs: []string{"intel/x64"}}
	host := &forge_hostaccess.Policy{BuildDirs: []string{filepath.Join(root, "skiffos")}}

	// Require a refusal before the build creates the checkout.
	ctrl := NewController(logrus.NewEntry(logrus.New()), conf, host)
	if err := ctrl.Execute(t.Context()); !errors.Is(err, forge_hostaccess.ErrDenied) {
		t.Fatalf("Execute() = %v, want ErrDenied", err)
	}
	if _, err := os.Stat(conf.SkiffDir); !os.IsNotExist(err) {
		t.Fatalf("the refused build touched its checkout: %v", err)
	}
}
