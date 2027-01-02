package bldr_platform

import (
	"testing"
)

func TestParseNativePlatformAcceptsArmNumericGoarm(t *testing.T) {
	t.Parallel()

	// Parsing desktop/linux/arm/6 must accept GOARM=6 instead of failing as unexpected.
	plat, err := ParseNativePlatform("desktop/linux/arm/6")
	if err != nil {
		t.Fatalf("ParseNativePlatform(desktop/linux/arm/6): %v", err)
	}
	if plat.GetGOOS() != "linux" || plat.GetGOARCH() != "arm" || plat.GetGOARM() != 6 {
		t.Fatalf("got (%s, %s, %d), want (linux, arm, 6)", plat.GetGOOS(), plat.GetGOARCH(), plat.GetGOARM())
	}
}
