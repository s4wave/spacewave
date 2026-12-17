import type {
  CreateSecretRequest,
  CreateSecretResponse,
  WriteSecretPayloadRequest,
  WriteSecretPayloadResponse,
} from './space.pb.js'

/**
 * PutSecretRequest names the Secret putSecret stores. On a first write every
 * field creates the Secret, as in createSecret. On a replacement only
 * kind, contentType and value are used: the Secret keeps its display name and
 * its grants, so readerPublicKeyPem and participantRole are ignored.
 */
export type PutSecretRequest = CreateSecretRequest

/** PutSecretResponse reports which half of putSecret ran. */
export interface PutSecretResponse {
  /** created is true when the Secret was new and this call created it. */
  created: boolean
  /** secret is the created Secret's redacted metadata, set when created. */
  secret?: CreateSecretResponse['secret']
}

/**
 * PutSecretOps is what putSecret needs from a Space: a way to tell whether the
 * World has an object at a key, and the two Secret writes. It has no delete,
 * so a put cannot remove a Secret.
 */
export interface PutSecretOps {
  /** objectExists reports whether the World holds any object at objectKey. */
  objectExists(objectKey: string, abortSignal?: AbortSignal): Promise<boolean>
  /** createSecret creates a Secret at a free key. */
  createSecret(
    request: CreateSecretRequest,
    abortSignal?: AbortSignal,
  ): Promise<CreateSecretResponse>
  /** writeSecretPayload replaces the payload of an existing Secret. */
  writeSecretPayload(
    request: WriteSecretPayloadRequest,
    abortSignal?: AbortSignal,
  ): Promise<WriteSecretPayloadResponse>
}

/**
 * putSecret creates the Secret at request.objectKey, or replaces its payload
 * when the key already holds an object. It follows the daemon's StoreSecret:
 * look the key up first, replace in place when it is there, and create when it
 * is not.
 *
 * It never deletes. A replacement goes through writeSecretPayload, so the
 * Secret stays at its key with its grants and there is no moment with no
 * Secret there. An existing object that is not a Secret of request.kind is
 * refused by writeSecretPayload and the error propagates.
 *
 * Two callers may both find the key free. The loser's create fails, and
 * putSecret looks the key up again: when an object is there now, the loser
 * replaces its payload, so the later write wins. When the key is still free,
 * the create failed for another reason and that error propagates. Every other
 * error, from the lookup or from a replacement, propagates without a fallback.
 */
export async function putSecret(
  ops: PutSecretOps,
  request: PutSecretRequest,
  abortSignal?: AbortSignal,
): Promise<PutSecretResponse> {
  // Refuse an empty key before any call, as the Space resource does.
  const objectKey = request.objectKey ?? ''
  if (!objectKey) {
    throw new Error('object_key cannot be empty')
  }

  // Replace in place when an object is already at the key.
  if (await ops.objectExists(objectKey, abortSignal)) {
    await replaceSecret(ops, request, abortSignal)
    return { created: false }
  }

  // Create the Secret when the key is free.
  try {
    const response = await ops.createSecret(request, abortSignal)
    return { created: true, secret: response.secret }
  } catch (err) {
    // Another caller may have taken the key since the lookup. Replace its
    // payload then, and rethrow when the key is still free.
    if (
      abortSignal?.aborted ||
      !(await ops.objectExists(objectKey, abortSignal))
    ) {
      throw err
    }
    await replaceSecret(ops, request, abortSignal)
    return { created: false }
  }
}

// replaceSecret writes request's payload into the existing Secret.
async function replaceSecret(
  ops: PutSecretOps,
  request: PutSecretRequest,
  abortSignal?: AbortSignal,
): Promise<void> {
  await ops.writeSecretPayload(
    {
      objectKey: request.objectKey,
      expectedKind: request.kind,
      contentType: request.contentType,
      value: request.value,
    },
    abortSignal,
  )
}
