package bldr_platform_go

import (
	"strconv"

	"github.com/pkg/errors"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
)

var (
	// ErrUnsupportedPlatform indicates the platform is not supported by the Go compiler.
	ErrUnsupportedPlatform = errors.New("unsupported go-compiler platform")
	// ErrTinyGoUnsupported indicates the platform does not support TinyGo.
	ErrTinyGoUnsupported = errors.New("go-compiler platform does not support tinygo; browser targets use GoScript")
)

// PlatformToGoEnv builds the Go environment variables for the desired platform.
func PlatformToGoEnv(plat bldr_platform.Platform) ([]string, error) {
	if plat == nil {
		return nil, errors.Wrap(ErrUnsupportedPlatform, "platform is nil")
	}
	var vars []string
	switch p := plat.(type) {
	case *bldr_platform.NativePlatform:
		vars = append(vars, "GOOS="+p.GetGOOS())
		vars = append(vars, "GOARCH="+p.GetGOARCH())
		if goArm := p.GetGOARM(); goArm != 0 {
			vars = append(vars, "GOARM="+strconv.Itoa(goArm))
		}
	case *bldr_platform.JsPlatform:
		vars = append(vars, "GOOS=js", "GOARCH=wasm")
	case *bldr_platform.CloudflarePlatform:
		// GoScript-compiled code uses the js build constraint surface.
		vars = append(vars, "GOOS=js", "GOARCH=wasm")
	default:
		return nil, errors.Wrapf(ErrUnsupportedPlatform, "platform: %s", plat.GetPlatformID())
	}
	return vars, nil
}

// PlatformToTinyGoTarget converts a non-browser Go platform into a TinyGo target.
func PlatformToTinyGoTarget(plat bldr_platform.Platform) (string, error) {
	if plat == nil {
		return "", errors.Wrap(ErrTinyGoUnsupported, "platform is nil")
	}

	switch p := plat.(type) {
	case *bldr_platform.NativePlatform:
		if p.GetGOOS() == "js" {
			return "", errors.Wrapf(ErrTinyGoUnsupported, "browser target %s cannot use tinygo", plat.GetPlatformID())
		}
		if p.GetGOOS() == "wasi" && p.GetGOARCH() == "wasm" {
			return "wasm-unknown", nil
		}
		return "", errors.Wrapf(ErrTinyGoUnsupported, "platform: %s", plat.GetPlatformID())
	case *bldr_platform.JsPlatform, *bldr_platform.CloudflarePlatform:
		return "", errors.Wrapf(ErrTinyGoUnsupported, "browser target %s cannot use tinygo", plat.GetPlatformID())
	default:
		return "", errors.Wrapf(ErrTinyGoUnsupported, "platform: %s", plat.GetPlatformID())
	}
}
