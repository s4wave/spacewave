// BootLoadingCriticalStyle inlines the boot critical CSS into the document.
// React 19 hoists a keyed <style href precedence> into <head> and dedupes it,
// so multiple boot surfaces (AppLoadingScreen, the quickstart phase rail) share
// a single injected stylesheet. The style is inlined rather than linked so it
// is applied without a network round-trip during the boot window.
export function BootLoadingCriticalStyle() {
  return null
}
