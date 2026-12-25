// The @s4wave/ui kit as the host serves it to Space apps. The app compiler
// binds an app's @s4wave/ui import to this module. It stays out of web/ui,
// because the linter forbids restyling any component that web/ui exports and
// the kit exports Icon.
export * from '../../packages/ui/src/index.js'
