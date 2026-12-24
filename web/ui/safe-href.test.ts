import { describe, expect, it } from 'vitest'

import { safeHref } from './safe-href.js'

describe('safeHref', () => {
  it('passes through http and https URLs', () => {
    expect(safeHref('https://github.com/paralin')).toBe(
      'https://github.com/paralin',
    )
    expect(safeHref('http://example.com')).toBe('http://example.com')
  })

  it('passes through mailto and tel URLs', () => {
    expect(safeHref('mailto:hi@example.com')).toBe('mailto:hi@example.com')
    expect(safeHref('tel:+15551234567')).toBe('tel:+15551234567')
  })

  it('passes through relative URLs', () => {
    expect(safeHref('/blog/2026/04/post')).toBe('/blog/2026/04/post')
    expect(safeHref('./post')).toBe('./post')
    expect(safeHref('post')).toBe('post')
  })

  it('rejects javascript: and other dangerous schemes', () => {
    expect(safeHref('javascript:alert(1)')).toBe('#')
    expect(safeHref('JaVaScRiPt:alert(1)')).toBe('#')
    expect(safeHref('  javascript:alert(1)')).toBe('#')
    expect(safeHref('data:text/html,<script>alert(1)</script>')).toBe('#')
    expect(safeHref('vbscript:msgbox(1)')).toBe('#')
    expect(safeHref('file:///etc/passwd')).toBe('#')
  })

  it('rejects dangerous schemes obscured by characters the URL parser strips', () => {
    expect(safeHref('java\tscript:alert(1)')).toBe('#')
    expect(safeHref('java\nscript:alert(1)')).toBe('#')
    expect(safeHref('java\rscript:alert(1)')).toBe('#')
    expect(safeHref('javascript\t:alert(1)')).toBe('#')
    expect(safeHref('\x01javascript:alert(1)')).toBe('#')
    expect(safeHref('\x00 javascript:alert(1)')).toBe('#')
    expect(safeHref('\x1f\tdata:text/html,x')).toBe('#')
  })

  it('rejects dangerous schemes behind mixed whitespace and controls', () => {
    expect(safeHref('\u00a0\x01javascript:alert(1)')).toBe('#')
    expect(safeHref('\ufeff\x01file:///etc/passwd')).toBe('#')
    expect(safeHref('\x01\u2003\x02\u00a0data:text/html,x')).toBe('#')
    expect(safeHref('\u00a0\x01java\tscript:alert(1)\x01\u00a0')).toBe('#')
  })

  it('rejects a URL that names another host without a scheme', () => {
    expect(safeHref('//evil.com/path')).toBe('#')
    expect(safeHref('/\\evil.com')).toBe('#')
    expect(safeHref('\\\\evil.com')).toBe('#')
    expect(safeHref('\\/evil.com')).toBe('#')
    expect(safeHref('\\evil')).toBe('#')
    expect(safeHref('/\t/evil.com')).toBe('#')
    expect(safeHref('\u00a0\x01//evil.com')).toBe('#')
  })

  it('rejects a URL the parser cannot read', () => {
    expect(safeHref('https://')).toBe('#')
    expect(safeHref('http://[')).toBe('#')
  })

  it('returns the normalized URL for safe inputs', () => {
    expect(safeHref('\u00a0\x01https://example.com\x01\u00a0')).toBe(
      'https://example.com',
    )
    expect(safeHref('?tag=a#b')).toBe('?tag=a#b')
    expect(safeHref('#section')).toBe('#section')
    expect(safeHref('ht\ttps://example.com')).toBe('https://example.com')
    expect(safeHref('\x01/blog/post')).toBe('/blog/post')
  })

  it('returns # for empty or undefined', () => {
    expect(safeHref(undefined)).toBe('#')
    expect(safeHref(42)).toBe('#')
    expect(safeHref('')).toBe('#')
    expect(safeHref('   ')).toBe('#')
  })
})
