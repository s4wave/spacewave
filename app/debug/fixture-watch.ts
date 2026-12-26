import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'

// held yields one value and then stays open until the watcher leaves, as a
// watch stream with no further change does.
export async function* held<T>(
  value: T,
  signal: AbortSignal,
): AsyncGenerator<T> {
  yield value
  await new Promise<void>((resolve) =>
    signal.addEventListener('abort', () => resolve(), { once: true }),
  )
}

// never is a watch whose first value has not arrived.
export function never<T>(signal: AbortSignal): AsyncIterable<T> {
  const done = new Promise<IteratorResult<T>>((resolve) =>
    signal.addEventListener(
      'abort',
      () => resolve({ done: true, value: undefined }),
      { once: true },
    ),
  )
  return { [Symbol.asyncIterator]: () => ({ next: () => done }) }
}

// refused is the outcome of every write the demonstration offers.
export function refused(): Promise<never> {
  return Promise.reject(new Error('Demonstration data cannot be changed'))
}

// ready is a resource that already holds value.
export function ready<T>(value: T): Resource<T> {
  return { value, loading: false, error: null, retry: () => {} }
}
