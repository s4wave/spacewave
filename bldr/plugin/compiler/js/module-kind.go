package bldr_plugin_compiler_js

import (
	bldr_plugin_modulekind "github.com/s4wave/spacewave/bldr/plugin/modulekind"
)

// JsModuleKind aliases the JS module kind enum from bldr/plugin/modulekind so
// callers in the compiler package keep using the same Go type.
type JsModuleKind = bldr_plugin_modulekind.JsModuleKind

const (
	// JsModuleKind_JS_MODULE_KIND_INVALID is the invalid module kind.
	JsModuleKind_JS_MODULE_KIND_INVALID = bldr_plugin_modulekind.JsModuleKind_JS_MODULE_KIND_INVALID
	// JsModuleKind_JS_MODULE_KIND_BACKEND runs the module on the plugin backend.
	JsModuleKind_JS_MODULE_KIND_BACKEND = bldr_plugin_modulekind.JsModuleKind_JS_MODULE_KIND_BACKEND
	// JsModuleKind_JS_MODULE_KIND_FRONTEND runs the module on the plugin frontend.
	JsModuleKind_JS_MODULE_KIND_FRONTEND = bldr_plugin_modulekind.JsModuleKind_JS_MODULE_KIND_FRONTEND
)
