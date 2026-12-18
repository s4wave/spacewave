// Adapted from Beautiful UI's CodeBlock
// (https://www.beautifului.dev/#code-block).
// Copyright (c) 2026 Shane Levine. Licensed under the MIT License; the full
// license text is in ATTRIBUTION.md.
// SPDX-License-Identifier: MIT
/**
 * listingLines is the lines a listing numbers: trailing whitespace is cut,
 * blank lines inside count, and blank text has none. A row that states a
 * listing's size counts with it so the two agree.
 */
export function listingLines(text: string): string[] {
  const trimmed = text.trimEnd()
  return trimmed ? trimmed.split('\n') : []
}
