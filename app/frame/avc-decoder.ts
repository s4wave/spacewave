import type { PictureFormat } from '@s4wave/media/frametrack/frametrack.pb.js'
import type { Frame } from '@s4wave/media/track/track.pb.js'

/** PictureGroup is the group a keyframe opened: its sequence and format. */
export interface PictureGroup {
  /** sequence is the Device's group counter, rising with each new group. */
  sequence: bigint
  /** format describes every picture in the group. */
  format: PictureFormat
}

// decodeWindow caps the frames waiting for the browser's decoder while
// tolerating brief 2-frame QUIC bursts without tearing down VideoToolbox.
const decodeWindow = 3

/** sameFormat reports whether two AVC PictureFormats share codec, size, and avcC bytes. */
function sameFormat(
  a: PictureFormat | undefined,
  b: PictureFormat | undefined,
): boolean {
  if (!a || !b) return false
  if (a.codec !== b.codec || a.width !== b.width || a.height !== b.height) {
    return false
  }
  const da = a.decoderDescription
  const db = b.decoderDescription
  if (!da || !db || da.byteLength !== db.byteLength) return false
  for (let i = 0; i < da.byteLength; i++) {
    if (da[i] !== db[i]) return false
  }
  return true
}

/** AvcDecoder decodes a contiguous prefix of each AVC group, reusing one warm
 * hardware VideoDecoder across unchanged GOPs to avoid per-keyframe stalls. */
export class AvcDecoder {
  /** group is the latest group seen, including a group awaiting a keyframe. */
  private group = 0n

  /** decoder holds the active hardware codec state. */
  private decoder: VideoDecoder | undefined

  /** activeFormat records the PictureFormat configured on decoder. */
  private activeFormat: PictureFormat | undefined

  /** needsKeyframe rejects delta frames after a group cut or decode error. */
  private needsKeyframe = true

  constructor(
    private readonly show: (picture: VideoFrame) => void,
    private readonly fail: (error: DOMException) => void,
  ) {}

  /** push accepts the next access unit, waiting for a keyframe after a gap.
   * Returns true when submitted to WebCodecs, false when dropped. */
  public push(
    group: PictureGroup,
    frame: Frame,
    timestampUs?: number,
  ): boolean {
    // Discard frames from older groups and detect new group boundaries.
    const sequence = group.sequence
    if (sequence < this.group) return false
    const groupChanged = sequence > this.group
    if (groupChanged) {
      this.group = sequence
      if (!frame.keyframe) {
        // A new group arrived without its leading keyframe; drop until IDR.
        this.needsKeyframe = true
        return false
      }
    }

    // Never feed a delta while waiting for a keyframe after a cut or error.
    if (this.needsKeyframe && !frame.keyframe) return false

    // Reuse the warm hardware VideoDecoder when format is unchanged and queue
    // has headroom; reopen only on format change, closed state, or queue bloat.
    let decoder = this.decoder
    if (frame.keyframe) {
      const canReuse =
        decoder !== undefined &&
        decoder.state === 'configured' &&
        sameFormat(this.activeFormat, group.format) &&
        decoder.decodeQueueSize < decodeWindow &&
        !this.needsKeyframe
      if (!canReuse) {
        this.close()
        decoder = this.open(group.format)
      }
      this.needsKeyframe = false
    }
    if (!decoder || decoder.state !== 'configured') return false

    // A full queue cuts this group. Deltas after the cut need the lost frame.
    const data = frame.data
    if (!data?.byteLength || decoder.decodeQueueSize >= decodeWindow) {
      this.close()
      return false
    }

    // Decode this picture with its caller-assigned correlation token or source timestamp.
    const timestamp =
      timestampUs ??
      (Number(frame.capturedAtUs ?? 0n) ||
        (frame.capturedAt?.getTime() ?? 0) * 1000)
    try {
      decoder.decode(
        new EncodedVideoChunk({
          type: frame.keyframe ? 'key' : 'delta',
          timestamp,
          data: data as BufferSource,
        }),
      )
      return true
    } catch (error) {
      this.close()
      if (!(error instanceof DOMException) || error.name !== 'DataError') {
        throw error
      }
      return false
    }
  }

  /** close releases the active decoder and retires any pending output. */
  public close(): void {
    const decoder = this.decoder
    this.decoder = undefined
    this.activeFormat = undefined
    this.needsKeyframe = true
    if (decoder && decoder.state !== 'closed') decoder.close()
  }

  /** open configures WebCodecs for the access units in one group. */
  private open(format: PictureFormat): VideoDecoder {
    // The configuration record supplies both the codec ID and parameter sets.
    if (typeof VideoDecoder === 'undefined') {
      throw new Error('This browser cannot decode H.264 pictures.')
    }
    const description = format.decoderDescription
    if (!description || description.byteLength < 7 || description[0] !== 1) {
      throw new Error('The Device sent an invalid H.264 decoder description.')
    }
    const profile = Array.from(description.subarray(1, 4), (byte) =>
      byte.toString(16).padStart(2, '0'),
    ).join('')

    // Output from a retired decoder must never replace the last picture.
    const decoder = new VideoDecoder({
      output: (picture) => {
        if (this.decoder === decoder) this.show(picture)
        else picture.close()
      },
      error: (error) => {
        if (this.decoder !== decoder) return
        this.close()
        if (error.name === 'NotSupportedError') this.fail(error)
      },
    })
    this.decoder = decoder
    this.activeFormat = format

    // AVC access units use length-prefixed NAL units and a separate description.
    decoder.configure({
      codec: `avc1.${profile}`,
      codedWidth: format.width,
      codedHeight: format.height,
      description: description as BufferSource,
      optimizeForLatency: true,
    })
    return decoder
  }
}
