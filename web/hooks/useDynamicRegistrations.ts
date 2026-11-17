import { useCallback, useMemo, useReducer } from 'react'
import { useWatchStateRpc } from '@aptre/bldr-react'
import type { Root } from '@s4wave/sdk/root'

/** useDynamicRegistrations retains mapped identities while registrations agree. */
export function useDynamicRegistrations<TReq, TResp, TReg, TOutput>(
  root: Root | null | undefined,
  createStream: (
    root: Root,
    req: TReq,
    signal: AbortSignal,
  ) => AsyncIterable<TResp>,
  emptyReq: TReq,
  reqEquals: (a: TReq, b: TReq) => boolean,
  respEquals: (a: TResp, b: TResp) => boolean,
  getRegistrations: (resp: TResp | null) => TReg[],
  mapper: (reg: TReg) => TOutput | null,
  registrationEquals: (a: TReg, b: TReg) => boolean = Object.is,
): TOutput[] {
  // The mounted root owns its registry subscription and its projection cache.
  const watchFn = useCallback(
    (_: TReq, signal: AbortSignal) => {
      if (!root) return null
      return createStream(root, _, signal)
    },
    [root, createStream],
  )
  const watchState = useWatchStateRpc(watchFn, emptyReq, reqEquals, respEquals)

  // Project each watched snapshot while retaining unchanged mapped identities.
  const registrations = useMemo(
    () => (root ? getRegistrations(watchState) : []),
    [root, watchState, getRegistrations],
  )
  type Input = {
    root: typeof root
    mapper: typeof mapper
    equals: typeof registrationEquals
    registrations: TReg[]
  }
  type Projection = Input & {
    rows: { registration: TReg; value: TOutput | null }[]
    values: TOutput[]
  }
  const project = (previous: Projection | null, input: Input): Projection => {
    const retained =
      previous !== null &&
      previous.root === input.root &&
      previous.mapper === input.mapper &&
      previous.equals === input.equals
        ? previous.rows
        : []
    const rows = input.registrations.map(
      (registration) =>
        retained.find((entry) =>
          input.equals(entry.registration, registration),
        ) ?? {
          registration,
          value: input.mapper(registration),
        },
    )
    return {
      ...input,
      rows,
      values: rows.flatMap((entry) =>
        entry.value === null ? [] : [entry.value],
      ),
    }
  }
  const input = { root, mapper, equals: registrationEquals, registrations }
  const [projection, reconcile] = useReducer(project, input, (initial) =>
    project(null, initial),
  )

  // React retries this render before committing a changed registry projection.
  if (
    projection.root !== root ||
    projection.mapper !== mapper ||
    projection.equals !== registrationEquals ||
    projection.registrations !== registrations
  ) {
    reconcile(input)
  }
  return root ? projection.values : []
}
