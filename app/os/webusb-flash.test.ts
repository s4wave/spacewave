import { describe, expect, it } from 'vitest'

import {
  type WebUSBDeviceLike,
  type WebUSBFlashProgress,
  writeImageOverWebUSB,
} from './webusb-flash.js'

/** createFakeMassStorageDevice simulates a SCSI Bulk-Only USB storage device in memory. */
function createFakeMassStorageDevice(
  totalBlocks: number,
  blockSize: number,
  corruptReadback = false,
): { device: WebUSBDeviceLike; disk: Uint8Array } {
  const disk = new Uint8Array(totalBlocks * blockSize)
  let pendingOpcode = 0
  let pendingLba = 0
  let pendingCount = 0
  let pendingTag = 0
  let expectingDataOut = false
  let pendingInData: Uint8Array | null = null

  const device: WebUSBDeviceLike = {
    productName: 'Fake SD Reader',
    configuration: {
      interfaces: [
        {
          interfaceNumber: 0,
          alternates: [
            {
              interfaceClass: 0x08,
              interfaceSubclass: 0x06,
              interfaceProtocol: 0x50,
              endpoints: [
                { endpointNumber: 1, direction: 'in', type: 'bulk' },
                { endpointNumber: 2, direction: 'out', type: 'bulk' },
              ],
            },
          ],
        },
      ],
    },
    async open() {},
    async close() {},
    async selectConfiguration() {},
    async claimInterface() {},
    async releaseInterface() {},
    async transferOut(_ep, data) {
      const bytes =
        data instanceof Uint8Array
          ? data
          : ArrayBuffer.isView(data)
            ? new Uint8Array(data.buffer, data.byteOffset, data.byteLength)
            : new Uint8Array(data)
      if (!expectingDataOut) {
        const view = new DataView(
          bytes.buffer,
          bytes.byteOffset,
          bytes.byteLength,
        )
        pendingTag = view.getUint32(4, true)
        pendingOpcode = bytes[15]
        if (pendingOpcode === 0x25) {
          const cap = new Uint8Array(8)
          const capView = new DataView(cap.buffer)
          capView.setUint32(0, totalBlocks - 1, false)
          capView.setUint32(4, blockSize, false)
          pendingInData = cap
        } else if (pendingOpcode === 0x28 || pendingOpcode === 0x2a) {
          pendingLba = view.getUint32(17, false)
          pendingCount = view.getUint16(22, false)
          if (pendingOpcode === 0x2a) {
            expectingDataOut = true
          } else {
            const start = pendingLba * blockSize
            const slice = disk.slice(start, start + pendingCount * blockSize)
            if (corruptReadback && slice.length > 0) {
              slice[0] ^= 0xff
            }
            pendingInData = slice
          }
        }
      } else {
        disk.set(bytes, pendingLba * blockSize)
        expectingDataOut = false
      }
      return { status: 'ok', bytesWritten: bytes.byteLength }
    },
    async transferIn(_ep, length) {
      if (pendingInData) {
        const out = pendingInData
        pendingInData = null
        return {
          status: 'ok',
          data: new DataView(out.buffer, out.byteOffset, out.byteLength),
        }
      }
      const csw = new Uint8Array(length)
      const view = new DataView(csw.buffer)
      view.setUint32(0, 0x53425355, true)
      view.setUint32(4, pendingTag, true)
      csw[12] = 0
      return { status: 'ok', data: view }
    },
  }
  return { device, disk }
}

describe('writeImageOverWebUSB', () => {
  it('writes blocks over SCSI BOT and verifies SHA-256 readback', async () => {
    // Write a 1200-byte payload onto a simulated 512-byte sector SD card.
    const { device, disk } = createFakeMassStorageDevice(16, 512)
    const image = new Uint8Array(1200)
    for (let i = 0; i < image.length; i++) {
      image[i] = (i * 31) & 0xff
    }
    const events: WebUSBFlashProgress[] = []

    const digest = await writeImageOverWebUSB(device, image, (p) =>
      events.push(p),
    )

    expect(digest).toMatch(/^[0-9a-f]{64}$/)
    expect(disk.subarray(0, image.length)).toEqual(image)
    expect(events.some((e) => e.phase === 'writing')).toBe(true)
    expect(events.some((e) => e.phase === 'verifying')).toBe(true)
  })

  it('rejects images larger than device capacity and detects readback corruption', async () => {
    // Verify capacity overflow and SHA-256 readback mismatch both throw.
    const tiny = createFakeMassStorageDevice(1, 512)
    await expect(
      writeImageOverWebUSB(tiny.device, new Uint8Array(1024)),
    ).rejects.toThrow(/exceeds device capacity/i)

    const corrupt = createFakeMassStorageDevice(8, 512, true)
    await expect(
      writeImageOverWebUSB(corrupt.device, new Uint8Array([1, 2, 3, 4])),
    ).rejects.toThrow(/digest mismatch/i)
  })
})
