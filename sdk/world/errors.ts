import { ErrorCode as RpcErrorCode } from '../../net/rpc/errcode/errcode.pb.js'
import { WorldErrorCode } from './world.pb.js'

// rejectionBrand brands WorldOperationRejection, which carries an operation's
// stable application-defined refusal, such as a validation failure or a
// conflicting request.
const rejectionBrand = Symbol.for('spacewave.WorldOperationRejection')

export class WorldOperationRejection extends Error {
  override readonly name = 'WorldOperationRejection'
  readonly [rejectionBrand] = true

  // Symbol.hasInstance lets client and plugin builds recognize the same public
  // error across bundles.
  static [Symbol.hasInstance](value: unknown): boolean {
    return (
      value instanceof Error &&
      rejectionBrand in value &&
      value[rejectionBrand] === true
    )
  }

  constructor(
    readonly code: string,
    message: string,
  ) {
    super(message || code)
  }
}

// pluginOpTimeoutBrand brands PluginOpTimeoutError, which reports that the
// plugin handling an operation ran past the host's deadline and the host
// discarded the transaction, so the operation wrote nothing and sending it
// again is safe. The host reports a timeout it cannot prove kept nothing as a
// plain error instead.
const pluginOpTimeoutBrand = Symbol.for('spacewave.PluginOpTimeoutError')

export class PluginOpTimeoutError extends Error {
  override readonly name = 'PluginOpTimeoutError'
  readonly [pluginOpTimeoutBrand] = true

  // Symbol.hasInstance lets client and plugin builds recognize the same public
  // error across bundles.
  static [Symbol.hasInstance](value: unknown): boolean {
    return (
      value instanceof Error &&
      pluginOpTimeoutBrand in value &&
      value[pluginOpTimeoutBrand] === true
    )
  }

  constructor() {
    super('the plugin did not finish in time, so nothing was changed')
  }
}

// pluginUnavailableBrand brands PluginUnavailableError, which reports that the
// plugin handling an operation could not be reached: its load failed or did not
// finish in time. The host never sent the operation or opened a transaction, so
// nothing was written and sending it again is safe.
const pluginUnavailableBrand = Symbol.for('spacewave.PluginUnavailableError')

export class PluginUnavailableError extends Error {
  override readonly name = 'PluginUnavailableError'
  readonly [pluginUnavailableBrand] = true

  // Symbol.hasInstance lets client and plugin builds recognize the same public
  // error across bundles.
  static [Symbol.hasInstance](value: unknown): boolean {
    return (
      value instanceof Error &&
      pluginUnavailableBrand in value &&
      value[pluginUnavailableBrand] === true
    )
  }

  constructor() {
    super('the plugin could not be reached, so nothing was changed')
  }
}

// pluginExecutableMissingBrand brands PluginExecutableMissingError, which
// reports that the plugin build an operation is pinned to has no executable for
// this device's platform. The host never sent the operation or opened a
// transaction, so nothing was written. Sending it again on this device fails
// the same way. A device the build supports can apply it.
const pluginExecutableMissingBrand = Symbol.for(
  'spacewave.PluginExecutableMissingError',
)

export class PluginExecutableMissingError extends Error {
  override readonly name = 'PluginExecutableMissingError'
  readonly [pluginExecutableMissingBrand] = true

  // Symbol.hasInstance lets client and plugin builds recognize the same public
  // error across bundles.
  static [Symbol.hasInstance](value: unknown): boolean {
    return (
      value instanceof Error &&
      pluginExecutableMissingBrand in value &&
      value[pluginExecutableMissingBrand] === true
    )
  }

  constructor() {
    super('the plugin has no build for this device, so nothing was changed')
  }
}

// replayWaitBrand brands ReplayWaitError, which reports that the World took no
// write because its replay is not caught up: it is opening, or waits at an
// operation for a handler this device lacks or a plugin's approval. Nothing was
// written and reads go on. The write may be sent again once
// SharedObjectHealth.replay is caught_up.
const replayWaitBrand = Symbol.for('spacewave.ReplayWaitError')

export class ReplayWaitError extends Error {
  override readonly name = 'ReplayWaitError'
  readonly [replayWaitBrand] = true

  // Symbol.hasInstance lets client and plugin builds recognize the same public
  // error across bundles.
  static [Symbol.hasInstance](value: unknown): boolean {
    return (
      value instanceof Error &&
      replayWaitBrand in value &&
      value[replayWaitBrand] === true
    )
  }

  constructor() {
    super('the Space is catching up and is read only until it does')
  }
}

// durabilityUnknownBrand brands DurabilityUnknownError, which reports a write
// whose outcome is unknown: the World may or may not hold it. It is not a
// refusal, so the caller must not send the same write again as if nothing was
// written. The caller reads the World to learn the outcome.
const durabilityUnknownBrand = Symbol.for('spacewave.DurabilityUnknownError')

export class DurabilityUnknownError extends Error {
  override readonly name = 'DurabilityUnknownError'
  readonly [durabilityUnknownBrand] = true

  // Symbol.hasInstance lets client and plugin builds recognize the same public
  // error across bundles.
  static [Symbol.hasInstance](value: unknown): boolean {
    return (
      value instanceof Error &&
      durabilityUnknownBrand in value &&
      value[durabilityUnknownBrand] === true
    )
  }

  constructor(message?: string) {
    super(message || 'world commit durability unknown')
  }
}

// typedError returns the typed error for a plugin's built-in code, or
// undefined for any other code.
function typedError(code: WorldErrorCode | undefined): Error | undefined {
  switch (code) {
    case WorldErrorCode.PLUGIN_OP_TIMEOUT:
      return new PluginOpTimeoutError()
    case WorldErrorCode.PLUGIN_UNAVAILABLE:
      return new PluginUnavailableError()
    case WorldErrorCode.PLUGIN_EXECUTABLE_MISSING:
      return new PluginExecutableMissingError()
  }
  return undefined
}

// typedErrorFromCodes restores a typed error from starpc error_codes carried
// on a World RPC response, matching an unknown durability outcome first.
export function typedErrorFromCodes(
  errorCodes?: readonly number[],
  errorMessage?: string,
): Error | undefined {
  if (!errorCodes?.length) return undefined
  if (errorCodes.includes(RpcErrorCode.WORLD_DURABILITY_UNKNOWN))
    return new DurabilityUnknownError(errorMessage)
  if (errorCodes.includes(RpcErrorCode.SOBJECT_REPLAY_WAITS))
    return new ReplayWaitError()
  if (errorCodes.includes(RpcErrorCode.COORD_STALE_GENERATION))
    return new WorldCommitError(
      WorldErrorCode.STALE_GENERATION,
      errorMessage ?? '',
    )
  if (errorCodes.includes(RpcErrorCode.WORLD_SUPERSEDED))
    return new WorldCommitError(
      WorldErrorCode.UNSPECIFIED,
      errorMessage || 'world write superseded',
      true,
    )
  return new Error(
    errorMessage ||
      `world request failed with error codes: ${errorCodes.join(', ')}`,
  )
}

// worldCommitBrand brands WorldCommitError, which reports a commit the World
// refused with a typed result, so nothing was committed. superseded is true
// when another writer advanced the World first (SUPERSEDED or
// STALE_GENERATION): the caller may retry from a new transaction. ROOT_NOT_HELD
// means the transaction's tree references a block the Volume does not hold.
const worldCommitBrand = Symbol.for('spacewave.WorldCommitError')

export class WorldCommitError extends Error {
  override readonly name = 'WorldCommitError'
  readonly [worldCommitBrand] = true

  // Symbol.hasInstance lets client and plugin builds recognize the same public
  // error across bundles.
  static [Symbol.hasInstance](value: unknown): boolean {
    return (
      value instanceof Error &&
      worldCommitBrand in value &&
      value[worldCommitBrand] === true
    )
  }

  private readonly isSuperseded: boolean

  constructor(
    readonly code: WorldErrorCode,
    message: string,
    superseded = false,
  ) {
    super(message || `world commit refused: ${WorldErrorCode[code]}`)
    this.isSuperseded = superseded || code === WorldErrorCode.STALE_GENERATION
  }

  // superseded reports whether another writer advanced the World first.
  get superseded(): boolean {
    return this.isSuperseded
  }
}

// CommitErrorResponse is the error part of a World transaction's Commit
// response.
export interface CommitErrorResponse {
  errorCode?: WorldErrorCode
  errorMessage?: string
  errorCodes?: readonly number[]
}

// throwCommitError throws the typed refusal a CommitTx response carries as
// WorldCommitError, and returns when the commit published.
export function throwCommitError(response: CommitErrorResponse): void {
  const fromCodes = typedErrorFromCodes(
    response.errorCodes,
    response.errorMessage,
  )
  if (fromCodes) throw fromCodes
  if (response.errorCode)
    throw new WorldCommitError(response.errorCode, response.errorMessage ?? '')
}

// OperationResponse is the error part of a World or object operation response.
export interface OperationResponse {
  errorCode?: WorldErrorCode
  errorMessage?: string
  errorCodes?: readonly number[]
  rejectionCode?: string
  rejectionMessage?: string
}

// throwOperationError restores the typed rejection or error an operation
// response carries across the Resource RPC boundary. It returns only when the
// response carries no rejection, no error_codes, and no error code, so a
// refused or failed operation never reads as success.
export function throwOperationError(response: OperationResponse): void {
  if (response.rejectionCode)
    throw new WorldOperationRejection(
      response.rejectionCode,
      response.rejectionMessage ?? '',
    )
  const fromCodes = typedErrorFromCodes(
    response.errorCodes,
    response.errorMessage,
  )
  if (fromCodes) throw fromCodes
  const code = response.errorCode
  if (!code) return
  if (code === WorldErrorCode.UNHANDLED_OP)
    throw new Error('remote world operation unhandled')
  const err = typedError(code)
  if (err) throw err
  switch (code) {
    case WorldErrorCode.STALE_GENERATION:
    case WorldErrorCode.ROOT_NOT_HELD:
      throw new WorldCommitError(code, '')
  }
  throw new WorldOperationError(code)
}

// worldErrorCodeOf returns the WorldErrorCode that classifies err, as
// throwOperationError restores it, or UNSPECIFIED when err has no class. An
// unknown durability outcome has no code: a code reads as a refusal that wrote
// nothing, so a client could send the write again.
export function worldErrorCodeOf(err: unknown): WorldErrorCode {
  if (err instanceof PluginOpTimeoutError)
    return WorldErrorCode.PLUGIN_OP_TIMEOUT
  if (err instanceof PluginUnavailableError)
    return WorldErrorCode.PLUGIN_UNAVAILABLE
  if (err instanceof PluginExecutableMissingError)
    return WorldErrorCode.PLUGIN_EXECUTABLE_MISSING
  if (
    err instanceof WorldCommitError ||
    err instanceof WorldOperationError ||
    err instanceof WorldBatchRefusal
  )
    return err.code
  return WorldErrorCode.UNSPECIFIED
}

// worldOperationErrorBrand brands WorldOperationError, which reports an
// operation the World refused or failed with a built-in code that has no more
// specific error, including a code this build does not know. The operation did
// not succeed.
const worldOperationErrorBrand = Symbol.for('spacewave.WorldOperationError')

export class WorldOperationError extends Error {
  override readonly name = 'WorldOperationError'
  readonly [worldOperationErrorBrand] = true

  // Symbol.hasInstance lets client and plugin builds recognize the same public
  // error across bundles.
  static [Symbol.hasInstance](value: unknown): boolean {
    return (
      value instanceof Error &&
      worldOperationErrorBrand in value &&
      value[worldOperationErrorBrand] === true
    )
  }

  constructor(readonly code: WorldErrorCode) {
    super(`world operation failed: ${WorldErrorCode[code] ?? code}`)
  }
}

// WorldBatchRefusal refuses a World batch with a built-in code, such as an
// absent object a delete expected. failedIndex identifies the refused mutation.
export class WorldBatchRefusal extends Error {
  override readonly name = 'WorldBatchRefusal'

  constructor(
    readonly failedIndex: number,
    readonly code: WorldErrorCode,
  ) {
    super(
      `world batch mutation ${failedIndex} refused: ${WorldErrorCode[code]}`,
    )
  }
}

// BatchResponse is the error part of a World batch response.
export interface BatchResponse extends OperationResponse {
  failedIndex?: number
}

// throwBatchError throws the refusal a batch response carries: an op's
// rejection as WorldOperationRejection, a starpc error code or plugin code as
// its typed error, and another built-in code as WorldBatchRefusal.
export function throwBatchError(response: BatchResponse): void {
  if (response.rejectionCode) throwOperationError(response)
  const fromCodes = typedErrorFromCodes(
    response.errorCodes,
    response.errorMessage,
  )
  if (fromCodes) throw fromCodes
  const err = typedError(response.errorCode)
  if (err) throw err
  if (response.errorCode)
    throw new WorldBatchRefusal(response.failedIndex ?? 0, response.errorCode)
}
