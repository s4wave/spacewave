import { useMemo } from 'react'
import { Config as BlockEncCfg } from '@go/github.com/s4wave/spacewave/db/block/transform/blockenc/blockenc.pb.js'
import { BlockEnc } from '@go/github.com/s4wave/spacewave/db/util/blockenc/blockenc.pb.js'
import {
  Config as LZ4Cfg,
  BlockSize,
} from '@go/github.com/s4wave/spacewave/db/block/transform/lz4/lz4.pb.js'
import { Config as GzipCfg } from '@go/github.com/s4wave/spacewave/db/block/transform/gzip/gzip.pb.js'
import {
  Config as ChksumCfg,
  ChksumType,
} from '@go/github.com/s4wave/spacewave/db/block/transform/chksum/chksum.pb.js'
import type { StepConfig } from '@go/github.com/s4wave/spacewave/db/block/transform/transform.pb.js'
import type { TransformInfo } from '@s4wave/sdk/space/space.pb.js'

import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@s4wave/web/ui/tooltip.js'

// formatBytes formats a byte count as a human-readable string.
export function formatBytes(bytes: bigint | number): string {
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let size = typeof bytes === 'bigint' ? Number(bytes) : bytes
  let idx = 0
  while (size >= 1024 && idx < units.length - 1) {
    size /= 1024
    idx++
  }
  if (idx === 0) return `${size} ${units[idx]}`
  return `${size.toFixed(1)} ${units[idx]}`
}

// --- Step decoding ---

const STEP_BLOCKENC = 'hydra/transform/blockenc'
const STEP_LZ4 = 'hydra/transform/lz4'
const STEP_GZIP = 'hydra/transform/gzip'
const STEP_CHKSUM = 'hydra/transform/chksum'

interface StepInfo {
  label: string
  detail: string
  tooltip: string
  isEncryption: boolean
}

function decodeBlockEnc(config?: Uint8Array): {
  detail: string
  tooltip: string
} {
  let name = 'Unknown'
  if (config && config.length > 0) {
    try {
      const decoded = BlockEncCfg.fromBinary(config)
      switch (decoded.blockEnc) {
        case BlockEnc.BlockEnc_AES_256_GCM:
          name = 'AES-256-GCM'
          break
        case BlockEnc.BlockEnc_XCHACHA20_POLY1305:
          name = 'XChaCha20-Poly1305'
          break
        case BlockEnc.BlockEnc_SECRET_BOX:
          name = 'SecretBox'
          break
        case BlockEnc.BlockEnc_NONE:
          name = 'None'
          break
      }
    } catch {
      // fall back to unknown when the redacted config cannot be decoded
    }
  }
  return {
    detail: name,
    tooltip:
      'All data is encrypted on your device before storage. ' +
      `Using ${name} authenticated encryption. ` +
      'Only participants with the encryption key can read it.',
  }
}

function decodeLZ4(config?: Uint8Array): { detail: string; tooltip: string } {
  let blockSize = '4 MB'
  let level = 0
  if (config && config.length > 0) {
    try {
      const decoded = LZ4Cfg.fromBinary(config)
      level = decoded.compressionLevel ?? 0
      switch (decoded.blockSize) {
        case BlockSize.BlockSize_64KB:
          blockSize = '64 KB'
          break
        case BlockSize.BlockSize_256KB:
          blockSize = '256 KB'
          break
        case BlockSize.BlockSize_1MB:
          blockSize = '1 MB'
          break
      }
    } catch {
      // fall back to the default block size and compression level
    }
  }
  const parts = [`Block: ${blockSize}`]
  if (level > 0) parts.push(`Level: ${level}`)
  return {
    detail: `LZ4 (${parts.join(', ')})`,
    tooltip:
      'Data is compressed with LZ4 before storage to reduce size and transfer time. ' +
      `Block size: ${blockSize}.` +
      (level > 0 ? ` Compression level: ${level}.` : ''),
  }
}

function decodeGzip(config?: Uint8Array): { detail: string; tooltip: string } {
  let mode = 'Default'
  if (config && config.length > 0) {
    try {
      const decoded = GzipCfg.fromBinary(config)
      mode =
        decoded.compressionLevel === undefined || decoded.compressionLevel === 0
          ? 'Default'
          : `Level ${decoded.compressionLevel}`
    } catch {
      // fall back to the default compression mode
    }
  }
  return {
    detail: `Gzip ${mode}`,
    tooltip:
      `Data is compressed with Gzip (${mode} mode) before storage to reduce size and transfer time. ` +
      'Gzip is optimized for speed with good compression ratios.',
  }
}

function decodeChksum(config?: Uint8Array): {
  detail: string
  tooltip: string
} {
  let name = 'CRC64'
  if (config && config.length > 0) {
    try {
      const decoded = ChksumCfg.fromBinary(config)
      if (decoded.chksumType === ChksumType.ChksumType_CRC32) name = 'CRC32'
    } catch {
      // fall back to default name
    }
  }
  return {
    detail: name,
    tooltip: `A ${name} checksum is computed for each block to detect data corruption during storage or transfer.`,
  }
}

function parseStep(step: StepConfig): StepInfo {
  switch (step.id) {
    case STEP_BLOCKENC: {
      const { detail, tooltip } = decodeBlockEnc(step.config)
      return {
        label: 'Encryption',
        detail,
        tooltip,
        isEncryption: true,
      }
    }
    case STEP_LZ4: {
      const { detail, tooltip } = decodeLZ4(step.config)
      return {
        label: 'Compression',
        detail,
        tooltip,
        isEncryption: false,
      }
    }
    case STEP_GZIP: {
      const { detail, tooltip } = decodeGzip(step.config)
      return {
        label: 'Compression',
        detail,
        tooltip,
        isEncryption: false,
      }
    }
    case STEP_CHKSUM: {
      const { detail, tooltip } = decodeChksum(step.config)
      return {
        label: 'Integrity',
        detail,
        tooltip,
        isEncryption: false,
      }
    }
    default:
      return {
        label: step.id ?? 'Unknown',
        detail: step.config ? `${step.config.length} bytes` : '',
        tooltip: `Transform step: ${step.id ?? 'unknown'}`,
        isEncryption: false,
      }
  }
}

// --- Component ---

export interface TransformConfigDisplayProps {
  info: TransformInfo
}

// TransformConfigDisplay lists how the Space's blocks are stored as facts:
// encryption first, since it decides who can read the data, then each other
// step and the size on disk. Each fact explains itself on hover. It draws no
// card of its own, so it sits in the caller's card.
export function TransformConfigDisplay({ info }: TransformConfigDisplayProps) {
  const steps = useMemo(() => (info.steps ?? []).map(parseStep), [info.steps])
  const encryptionStep = steps.find((s) => s.isEncryption)
  const contentSteps = steps.filter((s) => !s.isEncryption)
  const grantCount = info.grantCount ?? 0
  const storageBytes = info.storageBytes ?? 0n

  return (
    <FactList>
      <Fact
        label="Encryption"
        value={encryptionStep?.detail ?? 'Not encrypted'}
        tooltip={
          encryptionStep?.tooltip ??
          'Data is not encrypted before storage. Anyone with access to the storage can read it.'
        }
      />
      {encryptionStep && grantCount > 0 && (
        <Fact
          label="Key holders"
          value={`${grantCount} ${grantCount === 1 ? 'member' : 'members'}`}
          tooltip="Members who hold the key that decrypts this Space."
        />
      )}
      {contentSteps.map((step) => (
        <Fact
          key={`${step.label}-${step.detail}`}
          label={step.label}
          value={step.detail}
          tooltip={step.tooltip}
        />
      ))}
      {storageBytes > 0n && (
        <Fact
          label="Size"
          value={formatBytes(storageBytes)}
          tooltip="Total storage used by this space on disk."
        />
      )}
    </FactList>
  )
}

// Fact is one storage fact with its explanation in a tooltip.
function Fact({
  label,
  value,
  tooltip,
}: {
  label: string
  value: string
  tooltip: string
}) {
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <div className="cursor-default">
          <FactRow label={label} value={value} kind="text" control={null} />
        </div>
      </TooltipTrigger>
      <TooltipContent side="top" className="max-w-64">
        {tooltip}
      </TooltipContent>
    </Tooltip>
  )
}
