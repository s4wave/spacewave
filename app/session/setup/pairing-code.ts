// cleanPairingCode keeps the letters and digits of a typed or pasted pairing
// code, upper-cased and cut to the code's 8 characters.
export function cleanPairingCode(value: string): string {
  return value
    .replace(/[^A-Za-z0-9]/g, '')
    .toUpperCase()
    .slice(0, 8)
}

// formatPairingCode groups a pairing code in two blocks of four.
export function formatPairingCode(code: string): string {
  return code.length > 4 ? `${code.slice(0, 4)} ${code.slice(4)}` : code
}

// extractDirectOffer reads a direct pairing offer from a scanned or pasted
// value, which is a pairing link that ends in the offer or the offer itself.
export function extractDirectOffer(value: string): string {
  return value.match(/#\/pair\/(.+)/)?.[1] ?? value
}
