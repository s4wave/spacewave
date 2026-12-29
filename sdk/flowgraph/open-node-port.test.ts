import { describe, expect, it } from 'vitest'

import { FlowgraphHandle } from './flowgraph.js'

describe('FlowgraphHandle.openNodePort', () => {
  const makeHandle = () => {
    const ref = {
      client: {
        request: () => {
          throw new Error('unexpected unary call')
        },
        stream: () => {
          throw new Error('unexpected stream call')
        },
      },
      release: () => {},
    }
    return new FlowgraphHandle(ref as never)
  }

  it('builds default and explicit Device-targeted routes', () => {
    const handle = makeHandle()
    expect(() => handle.openNodePort('pod', 'logs')).not.toThrow()
    expect(() =>
      handle.openNodePort('pod', 'logs', 'device/replica-b'),
    ).not.toThrow()
  })

  it('rejects raw control bytes and untrimmed or empty target Device keys before trimming', () => {
    const handle = makeHandle()
    const badDevices = [
      '',
      ' ',
      ' device/replica-b',
      'device/replica-b ',
      'device/replica-b\n',
      '\tdevice/replica-b',
      'device/replica-b\r',
      'device/replica-b\x00',
      'device/replica-b\x1b',
      'device/replica-b\x7f',
    ]
    for (const bad of badDevices) {
      expect(() => handle.openNodePort('pod', 'logs', bad)).toThrow()
    }
    expect(() => handle.openNodePort('pod\n', 'logs')).toThrow()
    expect(() => handle.openNodePort('pod', 'logs\r')).toThrow()
    expect(() => handle.openNodePort('.', 'logs')).toThrow()
    expect(() => handle.openNodePort('..', 'logs')).toThrow()
    expect(() => handle.openNodePort('pod', '.')).toThrow()
    expect(() => handle.openNodePort('pod', '..')).toThrow()
  })
})
