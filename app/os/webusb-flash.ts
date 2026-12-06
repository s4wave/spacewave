/** WebUSBTransferOutResult describes the subset of USBOutTransferResult used by BOT writes. */
export interface WebUSBTransferOutResult {
  status: 'ok' | 'stall' | 'babble'
  bytesWritten: number
}

/** WebUSBTransferInResult describes the subset of USBInTransferResult used by BOT reads. */
export interface WebUSBTransferInResult {
  status: 'ok' | 'stall' | 'babble'
  data?: DataView
}

/** WebUSBEndpointLike describes a USB bulk endpoint descriptor. */
export interface WebUSBEndpointLike {
  endpointNumber: number
  direction: 'in' | 'out'
  type: 'bulk' | 'interrupt' | 'isochronous'
}

/** WebUSBInterfaceLike describes a USB interface holding mass-storage bulk endpoints. */
export interface WebUSBInterfaceLike {
  interfaceNumber: number
  alternates: Array<{
    interfaceClass: number
    interfaceSubclass: number
    interfaceProtocol: number
    endpoints: WebUSBEndpointLike[]
  }>
}

/** WebUSBDeviceLike is the minimal WebUSB device contract for Mass Storage BOT flashing. */
export interface WebUSBDeviceLike {
  productName?: string
  configuration?: {
    interfaces: WebUSBInterfaceLike[]
  } | null
  open(): Promise<void>
  close(): Promise<void>
  selectConfiguration(configurationValue: number): Promise<void>
  claimInterface(interfaceNumber: number): Promise<void>
  releaseInterface(interfaceNumber: number): Promise<void>
  transferOut(
    endpointNumber: number,
    data: BufferSource,
  ): Promise<WebUSBTransferOutResult>
  transferIn(
    endpointNumber: number,
    length: number,
  ): Promise<WebUSBTransferInResult>
}

/** WebUSBFlashProgress reports streaming write and readback verification progress. */
export interface WebUSBFlashProgress {
  phase: 'writing' | 'verifying'
  bytesDone: number
  bytesTotal: number
}

/** WebUSBStorageEndpoints holds the claimed interface and bulk IN/OUT endpoint numbers. */
export interface WebUSBStorageEndpoints {
  interfaceNumber: number
  inEndpoint: number
  outEndpoint: number
}

const USB_CLASS_MASS_STORAGE = 0x08
const USB_SUBCLASS_SCSI = 0x06
const USB_PROTOCOL_BOT = 0x50
const CBW_SIGNATURE = 0x43425355
const CSW_SIGNATURE = 0x53425355
const CBW_LENGTH = 31
const CSW_LENGTH = 13
const SCSI_READ_CAPACITY_10 = 0x25
const SCSI_READ_10 = 0x28
const SCSI_WRITE_10 = 0x2a
const MAX_TRANSFER_BYTES = 64 * 1024

/** isWebUSBSupported reports whether the current browser exposes navigator.usb. */
export function isWebUSBSupported(): boolean {
  return (
    typeof navigator !== 'undefined' &&
    typeof (navigator as { usb?: unknown }).usb === 'object' &&
    (navigator as { usb?: { requestDevice?: unknown } }).usb?.requestDevice !==
      undefined
  )
}

/** requestWebUSBStorageDevice opens the browser WebUSB picker for Mass Storage BOT devices. */
export async function requestWebUSBStorageDevice(): Promise<WebUSBDeviceLike> {
  if (!isWebUSBSupported()) {
    throw new Error('WebUSB is not available in this browser')
  }
  const usb = (
    navigator as unknown as {
      usb: {
        requestDevice: (opts: {
          filters: Array<{
            classCode: number
            subclassCode: number
            protocolCode: number
          }>
        }) => Promise<WebUSBDeviceLike>
      }
    }
  ).usb
  return usb.requestDevice({
    filters: [
      {
        classCode: USB_CLASS_MASS_STORAGE,
        subclassCode: USB_SUBCLASS_SCSI,
        protocolCode: USB_PROTOCOL_BOT,
      },
    ],
  })
}

/** findMassStorageEndpoints locates the Bulk-Only Mass Storage interface and endpoints. */
export function findMassStorageEndpoints(
  device: WebUSBDeviceLike,
): WebUSBStorageEndpoints {
  // Scan interfaces for a SCSI Bulk-Only Mass Storage alternate with IN and OUT bulk endpoints.
  const interfaces = device.configuration?.interfaces ?? []
  for (const iface of interfaces) {
    for (const alt of iface.alternates) {
      if (
        alt.interfaceClass !== USB_CLASS_MASS_STORAGE ||
        alt.interfaceSubclass !== USB_SUBCLASS_SCSI ||
        alt.interfaceProtocol !== USB_PROTOCOL_BOT
      ) {
        continue
      }
      const inEp = alt.endpoints.find(
        (ep) => ep.type === 'bulk' && ep.direction === 'in',
      )
      const outEp = alt.endpoints.find(
        (ep) => ep.type === 'bulk' && ep.direction === 'out',
      )
      if (inEp && outEp) {
        return {
          interfaceNumber: iface.interfaceNumber,
          inEndpoint: inEp.endpointNumber,
          outEndpoint: outEp.endpointNumber,
        }
      }
    }
  }
  throw new Error(
    'Selected USB device has no SCSI Bulk-Only Mass Storage interface',
  )
}

/** buildCBW encodes a 31-byte USB Mass Storage Command Block Wrapper. */
export function buildCBW(
  tag: number,
  transferLength: number,
  directionIn: boolean,
  cdb: Uint8Array,
): Uint8Array<ArrayBuffer> {
  // Populate the CBW header fields in little-endian order followed by the SCSI CDB.
  const buf = new Uint8Array(CBW_LENGTH)
  const view = new DataView(buf.buffer)
  view.setUint32(0, CBW_SIGNATURE, true)
  view.setUint32(4, tag >>> 0, true)
  view.setUint32(8, transferLength >>> 0, true)
  buf[12] = directionIn ? 0x80 : 0x00
  buf[13] = 0
  buf[14] = cdb.length
  buf.set(cdb.subarray(0, 16), 15)
  return buf
}

/** parseCSW validates a 13-byte USB Mass Storage Command Status Wrapper. */
export function parseCSW(
  data: DataView | undefined,
  expectedTag: number,
): void {
  // Verify length, signature, matching command tag, and zero pass status.
  if (!data || data.byteLength < CSW_LENGTH) {
    throw new Error('WebUSB flash: short CSW response')
  }
  const sig = data.getUint32(0, true)
  const tag = data.getUint32(4, true)
  const status = data.getUint8(12)
  if (sig !== CSW_SIGNATURE) {
    throw new Error(`WebUSB flash: invalid CSW signature 0x${sig.toString(16)}`)
  }
  if (tag !== expectedTag >>> 0) {
    throw new Error(`WebUSB flash: CSW tag mismatch (${tag} != ${expectedTag})`)
  }
  if (status !== 0) {
    throw new Error(`WebUSB flash: SCSI command failed with status ${status}`)
  }
}

/** writeImageOverWebUSB writes imageBytes to a USB Mass Storage device and verifies SHA-256 readback. */
export async function writeImageOverWebUSB(
  device: WebUSBDeviceLike,
  imageBytes: Uint8Array,
  onProgress?: (progress: WebUSBFlashProgress) => void,
): Promise<string> {
  // Open the device, select configuration 1 if unset, and claim the mass-storage interface.
  if (imageBytes.byteLength === 0) {
    throw new Error('WebUSB flash: image payload is empty')
  }
  await device.open()
  if (!device.configuration) {
    await device.selectConfiguration(1)
  }
  const eps = findMassStorageEndpoints(device)
  await device.claimInterface(eps.interfaceNumber)

  let tag = 1
  try {
    // Query block count and block size via SCSI READ CAPACITY(10) and check image fit.
    const capCdb = new Uint8Array(10)
    capCdb[0] = SCSI_READ_CAPACITY_10
    const capData = await scsiRead(device, eps, tag++, capCdb, 8)
    const capView = new DataView(
      capData.buffer,
      capData.byteOffset,
      capData.byteLength,
    )
    const lastLba = capView.getUint32(0, false)
    const blockSize = capView.getUint32(4, false)
    if (blockSize === 0) {
      throw new Error('WebUSB flash: device reported zero block size')
    }
    const capacityBytes = (lastLba + 1) * blockSize
    const totalBlocks = Math.ceil(imageBytes.byteLength / blockSize)
    const paddedBytes = totalBlocks * blockSize
    if (paddedBytes > capacityBytes) {
      throw new Error(
        `WebUSB flash: image (${paddedBytes} bytes) exceeds device capacity (${capacityBytes} bytes)`,
      )
    }

    // Stream image blocks via SCSI WRITE(10), zero-padding any trailing partial block.
    const blocksPerChunk = Math.max(
      1,
      Math.floor(MAX_TRANSFER_BYTES / blockSize),
    )
    for (let lba = 0; lba < totalBlocks; lba += blocksPerChunk) {
      const count = Math.min(blocksPerChunk, totalBlocks - lba)
      const chunkLen = count * blockSize
      const chunk = new Uint8Array(chunkLen)
      const srcStart = lba * blockSize
      const srcEnd = Math.min(imageBytes.byteLength, srcStart + chunkLen)
      chunk.set(imageBytes.subarray(srcStart, srcEnd), 0)
      // oxlint-disable-next-line react-doctor/async-await-in-loop -- USB Mass Storage BOT requires sequential CBW/CSW transfers
      await scsiWrite(
        device,
        eps,
        tag++,
        buildRW10CDB(SCSI_WRITE_10, lba, count),
        chunk,
      )
      onProgress?.({
        phase: 'writing',
        bytesDone: srcEnd,
        bytesTotal: imageBytes.byteLength,
      })
    }

    // Read back written blocks via SCSI READ(10) and verify the SHA-256 digest matches.
    const readBack = new Uint8Array(imageBytes.byteLength)
    for (let lba = 0; lba < totalBlocks; lba += blocksPerChunk) {
      const count = Math.min(blocksPerChunk, totalBlocks - lba)
      // oxlint-disable-next-line react-doctor/async-await-in-loop -- USB Mass Storage BOT requires sequential CBW/CSW transfers
      const data = await scsiRead(
        device,
        eps,
        tag++,
        buildRW10CDB(SCSI_READ_10, lba, count),
        count * blockSize,
      )
      const dstStart = lba * blockSize
      const copyLen = Math.min(
        imageBytes.byteLength - dstStart,
        data.byteLength,
      )
      readBack.set(data.subarray(0, copyLen), dstStart)
      onProgress?.({
        phase: 'verifying',
        bytesDone: dstStart + copyLen,
        bytesTotal: imageBytes.byteLength,
      })
    }

    const wantHex = await sha256Hex(imageBytes)
    const gotHex = await sha256Hex(readBack)
    if (gotHex !== wantHex) {
      throw new Error('WebUSB flash: readback SHA-256 digest mismatch')
    }
    return wantHex
  } finally {
    await device.releaseInterface(eps.interfaceNumber).catch(() => {})
    await device.close().catch(() => {})
  }
}

/** buildRW10CDB constructs a 10-byte SCSI READ(10) or WRITE(10) command descriptor block. */
function buildRW10CDB(
  opcode: number,
  lba: number,
  blockCount: number,
): Uint8Array {
  const cdb = new Uint8Array(10)
  const view = new DataView(cdb.buffer)
  cdb[0] = opcode
  view.setUint32(2, lba >>> 0, false)
  view.setUint16(7, blockCount & 0xffff, false)
  return cdb
}

/** scsiRead executes a BOT data-in SCSI command and returns the received bytes. */
async function scsiRead(
  device: WebUSBDeviceLike,
  eps: WebUSBStorageEndpoints,
  tag: number,
  cdb: Uint8Array,
  length: number,
): Promise<Uint8Array> {
  // Send CBW, read the data stage, and verify the trailing CSW.
  const outRes = await device.transferOut(
    eps.outEndpoint,
    buildCBW(tag, length, true, cdb),
  )
  if (outRes.status !== 'ok') {
    throw new Error(`WebUSB flash: CBW transfer failed (${outRes.status})`)
  }
  const inRes = await device.transferIn(eps.inEndpoint, length)
  if (inRes.status !== 'ok' || !inRes.data) {
    throw new Error(`WebUSB flash: data-in transfer failed (${inRes.status})`)
  }
  const cswRes = await device.transferIn(eps.inEndpoint, CSW_LENGTH)
  if (cswRes.status !== 'ok') {
    throw new Error(`WebUSB flash: CSW transfer failed (${cswRes.status})`)
  }
  parseCSW(cswRes.data, tag)
  return new Uint8Array(
    inRes.data.buffer,
    inRes.data.byteOffset,
    inRes.data.byteLength,
  )
}

/** scsiWrite executes a BOT data-out SCSI command and validates its CSW. */
async function scsiWrite(
  device: WebUSBDeviceLike,
  eps: WebUSBStorageEndpoints,
  tag: number,
  cdb: Uint8Array,
  payload: Uint8Array<ArrayBuffer>,
): Promise<void> {
  // Send CBW, stream the data-out payload, and verify the trailing CSW.
  const cbwRes = await device.transferOut(
    eps.outEndpoint,
    buildCBW(tag, payload.byteLength, false, cdb),
  )
  if (cbwRes.status !== 'ok') {
    throw new Error(`WebUSB flash: CBW transfer failed (${cbwRes.status})`)
  }
  const dataRes = await device.transferOut(eps.outEndpoint, payload)
  if (dataRes.status !== 'ok') {
    throw new Error(
      `WebUSB flash: data-out transfer failed (${dataRes.status})`,
    )
  }
  const cswRes = await device.transferIn(eps.inEndpoint, CSW_LENGTH)
  if (cswRes.status !== 'ok') {
    throw new Error(`WebUSB flash: CSW transfer failed (${cswRes.status})`)
  }
  parseCSW(cswRes.data, tag)
}

/** sha256Hex computes a lowercase hexadecimal SHA-256 digest of bytes via WebCrypto. */
async function sha256Hex(bytes: Uint8Array): Promise<string> {
  const copy = new Uint8Array(bytes.byteLength)
  copy.set(bytes)
  const digest = await crypto.subtle.digest('SHA-256', copy.buffer)
  return Array.from(new Uint8Array(digest), (b) =>
    b.toString(16).padStart(2, '0'),
  ).join('')
}
