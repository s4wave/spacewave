package chrometest

// opfsWorkerScriptEnvelope bounds page evaluation and returns watchdog state so
// worker hangs report the last browser-side marker before the Go test timeout.
const opfsWorkerScriptEnvelope = `async ({ script, args, timeoutMs }) => {
  const watchdog = window.__opfsChromeWorkerWatchdog
  if (!watchdog) {
    throw new Error('OPFS worker watchdog is not installed')
  }
  watchdog.reset()
  const run = (async () => {
    try {
      const fn = (0, eval)('(' + script + ')')
      const results = await fn(args)
      return {
        ...watchdog.snapshot(),
        status: 'ok',
        results,
      }
    } catch (reason) {
      watchdog.exception(reason)
      return {
        ...watchdog.snapshot(),
        status: 'exception',
        timeoutMs,
      }
    }
  })()
  const timeout = new Promise((resolve) => {
    setTimeout(() => {
      resolve({
        ...watchdog.snapshot(),
        status: 'timeout',
        timeoutMs,
      })
    }, timeoutMs)
  })
  return await Promise.race([run, timeout])
}`

// indexHTML hosts the browser worker lifecycle and synchronization helpers.
const indexHTML = `<!doctype html>
<html>
  <head>
    <meta charset="utf-8">
    <title>opfs chrome test</title>
  </head>
  <body>
    <script type="module">
      window.__opfsChromeWorkerWatchdog = createOpfsChromeWorkerWatchdog()
      window.runOpfsWorkers = async (workers) => {
        return await waitWorkers(workers.map((args) => runWorker(args)))
      }

      window.runOpfsWorkersStaged = async (readyWorkers, workers) => {
        const ready = readyWorkers.map((args) => runWorker(args))
        const readyResults = await Promise.all(ready.map((item) => item.ready))
        if (readyResults.some((result) => result.kind === 'result' && !result.ok)) {
          return compactResults(readyResults)
        }
        const started = workers.map((args) => runWorker(args))
        return await waitWorkers([...ready, ...started])
      }

      window.runOpfsBlockedLockWorkers = async (holderArgs, workers) => {
        const holder = runWorker(holderArgs)
        const holderReady = await holder.ready
        if (holderReady.kind === 'result') {
          return compactResults([holderReady])
        }
        const queued = workers.map((args) => runWorker(args))
        const queuedReady = await Promise.all(queued.map((item) => item.ready))
        if (queuedReady.some((result) => result.kind === 'result' && !result.ok)) {
          holder.stop()
          return compactResults(queuedReady)
        }
        const release = new BroadcastChannel('opfs-chrometest-counter-release:' + holderArgs.root)
        release.postMessage({ type: 'release' })
        release.close()
        return await waitWorkers([holder, ...queued])
      }

      window.runOpfsHeldLockCheck = async (holderArgs, checkArgs) => {
        const holder = runWorker(holderArgs)
        const holderReady = await holder.ready
        if (holderReady.kind === 'result') {
          return compactResults([holderReady])
        }
        const check = runWorker(checkArgs)
        const checkResults = await waitWorkers([check])
        if (checkResults.some((result) => !result.ok)) {
          holder.stop()
          return checkResults
        }
        const release = new BroadcastChannel('opfs-chrometest-counter-release:' + holderArgs.root)
        release.postMessage({ type: 'release' })
        release.close()
        const holderResults = await waitWorkers([holder])
        return [...checkResults, ...holderResults]
      }

      window.runOpfsTerminatedLockHolderWorkers = async (holderArgs, workers) => {
        const holder = runWorker(holderArgs)
        const holderReady = await holder.ready
        if (holderReady.kind === 'result') {
          return compactResults([holderReady])
        }
        const queued = workers.map((args) => runWorker(args))
        const queuedReady = await Promise.all(queued.map((item) => item.ready))
        if (queuedReady.some((result) => result.kind === 'result' && !result.ok)) {
          holder.stop()
          return compactResults(queuedReady)
        }
        holder.stop()
        return await waitWorkers(queued)
      }

      window.runOpfsTerminateReadyWorker = async (args) => {
        const worker = runWorker(args)
        const ready = await worker.ready
        if (ready.kind === 'result') {
          return compactResults([ready])
        }
        worker.stop()
        return [{
          kind: 'result',
          scenario: args.scenario,
          worker: args.worker ?? 0,
          ok: true,
          durationMs: 0,
        }]
      }

      function waitWorkers(items) {
        return new Promise((resolve) => {
          const results = new Array(items.length)
          let remaining = items.length
          let resolved = false
          for (const [index, item] of items.entries()) {
            item.done.then((result) => {
              if (resolved) {
                return
              }
              results[index] = result
              if (!result.ok) {
                resolved = true
                for (const other of items) {
                  other.stop()
                }
                resolve(compactResults(results))
                return
              }
              remaining--
              if (remaining === 0) {
                resolved = true
                resolve(results)
              }
            })
          }
        })
      }

      function compactResults(results) {
        return results.filter((result) => result)
      }

      function createOpfsChromeWorkerWatchdog() {
        let progress = null
        let exception = ''
        return {
          reset: () => {
            progress = null
            exception = ''
          },
          record: (data) => {
            progress = normalizeProgress(data)
          },
          exception: (reason) => {
            exception = describeBrowserError(reason)
          },
          snapshot: () => ({
            status: 'state',
            progress,
            exception,
          }),
        }
      }

      function normalizeProgress(data) {
        const progress = {
          scenario: data?.scenario ?? '',
          worker: data?.worker ?? 0,
          phase: data?.phase ?? '',
        }
        if (data?.offset !== undefined) {
          progress.offset = data.offset
        }
        if (data?.total !== undefined) {
          progress.total = data.total
        }
        return progress
      }

      function recordWorkerProgress(data, phase) {
        window.__opfsChromeWorkerWatchdog.record({
          scenario: data?.scenario ?? '',
          worker: data?.worker ?? 0,
          phase: data?.phase ?? phase,
          offset: data?.offset,
          total: data?.total,
        })
      }

      function describeBrowserError(reason) {
        if (!reason) {
          return ''
        }
        if (typeof reason === 'string') {
          return reason
        }
        if (typeof reason.stack === 'string') {
          return reason.stack
        }
        if (typeof reason.message === 'string') {
          return reason.message
        }
        return String(reason)
      }

      function runWorker(args) {
        let readyResolve
        recordWorkerProgress(args, 'start')
        const worker = new Worker('/worker.js', { type: 'classic' })
        const ready = new Promise((resolve) => {
          readyResolve = resolve
        })
        const done = new Promise((resolve) => {
          const fail = (message) => {
            worker.terminate()
            window.__opfsChromeWorkerWatchdog.exception(message)
            const data = {
              kind: 'result',
              scenario: args.scenario,
              worker: args.worker ?? 0,
              ok: false,
              error: message,
            }
            recordWorkerProgress(data, 'worker-error')
            readyResolve(data)
            resolve(data)
          }
          worker.onmessage = (event) => {
            const data = event.data
            if (data.kind === 'ready') {
              recordWorkerProgress(data, 'ready')
              readyResolve(data)
              return
            }
            if (data.kind === 'progress') {
              recordWorkerProgress(data, 'progress')
              console.log(formatProgress(data))
              return
            }
            if (data.kind === 'result') {
              recordWorkerProgress(data, data.ok ? 'result-ok' : 'result-error')
              worker.terminate()
              readyResolve(data)
              resolve(data)
            }
          }
          worker.onerror = (event) => {
            fail(event.message)
          }
          worker.postMessage(args)
        })
        return {
          ready,
          done,
          stop: () => {
            worker.terminate()
          },
        }
      }

      function formatProgress(data) {
        let msg = 'opfs worker progress scenario=' + (data.scenario ?? '') +
          ' worker=' + (data.worker ?? 0) +
          ' phase=' + (data.phase ?? '')
        if (data.offset !== undefined || data.total !== undefined) {
          msg += ' offset=' + (data.offset ?? 0) + ' total=' + (data.total ?? 0)
        }
        return msg
      }
    </script>
  </body>
</html>
`

// workerJS loads the compiled Go program inside a disposable worker.
const workerJS = `importScripts('/wasm_exec.js')

let __opfsChrometestCurrentArgs = null
function __opfsChrometestErrorText(reason) {
  if (reason && typeof reason === 'object' && typeof reason.stack === 'string') {
    return reason.stack
  }
  if (reason && typeof reason === 'object' && typeof reason.message === 'string') {
    return reason.message
  }
  return String(reason)
}
function __opfsChrometestPostUnhandled(reason) {
  const args = __opfsChrometestCurrentArgs ?? {}
  self.postMessage({
    kind: 'result',
    scenario: args.scenario ?? '',
    worker: args.worker ?? 0,
    ok: false,
    error: __opfsChrometestErrorText(reason),
  })
}
self.onerror = (message, source, lineno, colno, error) => {
  __opfsChrometestPostUnhandled(error || (String(message) + ' at ' + source + ':' + lineno + ':' + colno))
  return true
}
self.onunhandledrejection = (event) => {
  __opfsChrometestPostUnhandled(event.reason)
}

self.onmessage = async (event) => {
  const args = event.data
  __opfsChrometestCurrentArgs = args
  const go = new Go()
  go.argv = [
    'testprog',
    args.scenario ?? '',
    args.root ?? '',
    String(args.worker ?? 0),
    String(args.workers ?? 1),
    String(args.iterations ?? 1),
    String(args.batch ?? 1),
  ]
  self.__OPFS_CHROMETEST_ARGS = go.argv
  const res = await WebAssembly.instantiateStreaming(fetch('/testprog.wasm'), go.importObject)
  await go.run(res.instance)
}
`
