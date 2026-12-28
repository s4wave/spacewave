package determine_cjs_exports

import (
	"bytes"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// GetSupportedExtensions returns the list of file extensions determine-cjs-exports supports.
func GetSupportedExtensions() []string {
	return []string{"", ".js", ".ts", ".cjs", ".es", ".json"}
}

// SupportsExtension checks if the extension is supported.
func SupportsExtension(filename string) bool {
	// Normalize the requested extension and check the supported module formats.
	ext := filepath.Ext(filename)
	if ext == "" {
		ext = filename
	}
	ext = strings.TrimPrefix(ext, ".")
	ext = strings.TrimSpace(ext)
	if ext == "" {
		return true
	}
	return slices.Contains(GetSupportedExtensions(), "."+ext)
}

// CjsExportsResult is the result of calling determine-cjs-exports.
type CjsExportsResult struct {
	// Reexport is the re-exported module specifier, if any.
	Reexport string `json:"reexport,omitempty"`
	// ExportDefault reports whether the module exports a default value.
	ExportDefault bool `json:"exportDefault"`
	// Exports lists the detected named exports.
	Exports []string `json:"exports"`
	// Error holds the error message if analysis failed.
	Error string `json:"error"`
	// Stack holds the error stack trace if analysis failed.
	Stack string `json:"stack"`
}

// GenerateRemapExports generates a javascript file which imports and re-exports
// the exports from the commonjs module as an esm module.
func GenerateRemapExports(importPath string, result *CjsExportsResult) string {
	// Prepare the output buffer and discovered CommonJS exports.
	buf := bytes.NewBuffer(nil)
	exports := result.Exports

	// Emit module forwarding and the default and named export adapters.
	fmt.Fprintf(buf, "import * as __module from %q;\n", importPath)
	fmt.Fprintf(buf, "export * from %q;\n", importPath)
	fmt.Fprintf(buf, "const { default: __default, ...__rest } = __module;\n")
	fmt.Fprintf(buf, "export default (__default !== undefined ? __default : __rest);\n")
	if len(exports) > 0 {
		fmt.Fprintf(buf, "import __cjs_exports$ from %q;\n", importPath)
		fmt.Fprintf(buf, "export const { %s } = __cjs_exports$;\n", strings.Join(exports, ", "))
	}

	return buf.String()
}
