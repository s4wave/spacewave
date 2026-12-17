import { throwOperationError, worldErrorCodeOf } from '../../world/errors.js'
import {
  decodesErrorCode,
  KNOWN_ERROR_CODE,
} from '../../world/known-error-code.js'
import { WorldErrorCode } from '../../world/world.pb.js'
import type {
  ExecuteQuickstartRequest,
  ExecuteQuickstartResponse,
  SeedQuickstartRequest,
  SeedQuickstartResponse,
} from './registry.pb.js'
import type { QuickstartRegistryResourceService } from './registry_srpc.pb.js'

// QuickstartErrorResponse is the error part of a Quickstart response.
export interface QuickstartErrorResponse {
  errorCode?: WorldErrorCode
  errorMessage?: string
}

// throwQuickstartError throws the typed error a Quickstart response carries
// and returns when the response carries no error code. A response from a
// plugin or registry built before the field existed carries none, and reads as
// before: its failure arrived as an RPC error with a message only. A code this
// build does not decode throws a plain Error with the server's message.
export function throwQuickstartError(response: QuickstartErrorResponse): void {
  const code = response.errorCode
  if (!code) return
  const message = response.errorMessage ?? ''
  if (!decodesErrorCode(KNOWN_ERROR_CODE, code)) {
    throw new Error(
      message || `quickstart failed with unknown error code ${code}`,
    )
  }
  try {
    throwOperationError({ errorCode: code })
  } catch (typed) {
    // Keep the server's message beside the typed error's own.
    if (message && typed instanceof Error) typed.cause = new Error(message)
    throw typed
  }
  throw new Error(message || `quickstart failed with error code ${code}`)
}

// executeQuickstart runs a registered Quickstart through a registry client.
// It declares the error codes this build decodes, and throws the typed error a
// failed seed returns, so a caller tells a plugin timeout from a refusal by its
// class rather than its message.
export async function executeQuickstart(
  client: Pick<QuickstartRegistryResourceService, 'ExecuteQuickstart'>,
  request: ExecuteQuickstartRequest,
  abortSignal?: AbortSignal,
): Promise<ExecuteQuickstartResponse> {
  const response = await client.ExecuteQuickstart(
    { ...request, knownErrorCode: KNOWN_ERROR_CODE },
    abortSignal,
  )
  throwQuickstartError(response)
  return response
}

// seedErrorResponse returns the SeedQuickstart response for a failed seed. An
// error with a class that the registry decodes returns as the response's
// errorCode and errorMessage. Any other error is thrown, so it reaches the
// registry as an RPC error with its message only, as it does for a registry
// built before the field existed.
export function seedErrorResponse(
  request: SeedQuickstartRequest,
  err: unknown,
): SeedQuickstartResponse {
  const code = worldErrorCodeOf(err)
  const known = request.knownErrorCode ?? WorldErrorCode.UNSPECIFIED
  if (
    code === WorldErrorCode.UNSPECIFIED ||
    known === WorldErrorCode.UNSPECIFIED ||
    !decodesErrorCode(known, code) ||
    !decodesErrorCode(KNOWN_ERROR_CODE, code)
  ) {
    throw err
  }
  return {
    errorCode: code,
    errorMessage: err instanceof Error ? err.message : String(err),
  }
}
