import { describe, expect, it } from 'vitest'

import {
  bytesToHex,
  bytesToText,
  canRender,
  detectMode,
  hexToBytes,
  parseValue,
  renderValue,
} from './kv-encoding.js'

const encode = (text: string) => new TextEncoder().encode(text)

describe('kv-encoding', () => {
  it('round-trips text values', () => {
    const bytes = parseValue('hello', 'text')
    expect(bytesToText(bytes)).toBe('hello')
    expect(renderValue(bytes, 'text')).toBe('hello')
  })

  it('renders and parses hex with spaces and 0x prefixes', () => {
    expect(bytesToHex(new Uint8Array([0, 255, 16]))).toBe('00 ff 10')
    expect([...hexToBytes('00 ff 0x10')]).toEqual([0, 255, 16])
    expect(() => hexToBytes('abc')).toThrow(
      'Hex needs an even number of digits.',
    )
    expect(() => hexToBytes('zz')).toThrow(
      'Hex can only use the digits 0-9 and a-f.',
    )
    // A pair with one bad digit never reads as its leading digit alone.
    expect(() => hexToBytes('1g')).toThrow(
      'Hex can only use the digits 0-9 and a-f.',
    )
  })

  it('pretty-prints and parses JSON', () => {
    const bytes = encode('{"a":1}')
    expect(renderValue(bytes, 'json')).toBe('{\n  "a": 1\n}')
    expect(bytesToText(parseValue('{ "a": 1 }', 'json'))).toBe('{"a":1}')
    expect(() => parseValue('not json', 'json')).toThrow(
      /^This isn't valid JSON: ./,
    )
  })

  it('auto-detects the best display mode', () => {
    expect(detectMode(encode('{"a":1}'))).toBe('json')
    expect(detectMode(encode('plain text'))).toBe('text')
    expect(detectMode(new Uint8Array([0x00, 0x01, 0xff]))).toBe('hex')
    expect(detectMode(new Uint8Array())).toBe('text')
    expect(detectMode(encode('{ not really json'))).toBe('text')
  })

  it('reports which modes can show a value', () => {
    expect(canRender(encode('{"a":1}'), 'json')).toBe(true)
    expect(canRender(encode('plain'), 'json')).toBe(false)
    expect(canRender(new Uint8Array([0xff]), 'json')).toBe(false)
    expect(canRender(new Uint8Array([0xff]), 'text')).toBe(true)
    expect(canRender(new Uint8Array([0xff]), 'hex')).toBe(true)
  })
})
