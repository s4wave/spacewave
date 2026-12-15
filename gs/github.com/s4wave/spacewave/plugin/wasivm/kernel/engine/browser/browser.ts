// Package browser runs kernel guests on the browser's WebAssembly API. See
// the package's Go declaration for the design. This file is its implementation.
//
// A guest call is a Frame. A host import that returns a promise, or that took
// a snapshot, unwinds the guest with Asyncify: the import starts the unwind,
// the export returns, and Function.Call copies the unwound stack out of guest
// memory. Function.Call then awaits the host call, copies the stack back and
// calls the export again to rewind. The rewound import returns the host call's
// results. A snapshot keeps the copied stack, so restoring it rewinds to the
// same import again with other results, in the same instance or in a fork of
// it.
//
// A task is a guest call a host call can suspend: the call returns to its
// caller with the unwound stack kept aside. Resuming the task runs the host
// function again while the guest is still unwound, and rewinds the guest only
// once that call returns without suspending. The kernel switches between the
// threads of a process this way.

import * as $ from '@goscript/builtin/index.js'
import * as context from '@goscript/context/index.js'

import type * as engine from '@goscript/github.com/s4wave/spacewave/plugin/wasivm/kernel/engine/index.js'

import { Unwinder } from './unwinder.js'

// errSuspendedCapture is the error of a host call that both took a snapshot
// and suspended its task. A capture rewinds at once, which a suspension
// cannot.
const errSuspendedCapture = $.newError(
  'host call suspended its task after taking a snapshot',
)

// errTaskOver is the error of resuming a task whose call returned or failed.
const errTaskOver = $.newError('resume of a task that is over')

// errTaskNested is the error of resuming a task while another guest call of
// its instance is in progress.
const errTaskNested = $.newError('resume of a task inside another guest call')

// errNotUnwound is the error of resuming from a capture whose guest call
// failed before it unwound.
const errNotUnwound = $.newError(
  'resume of a snapshot the guest has not unwound to',
)

// frameKey is the context key of the Frame a host call runs in.
const frameKey = Symbol('browser.frame')

// Runtime compiles guests with WebAssembly.compile.
export class Runtime {
  // imports maps each defined module name to its host functions.
  private readonly imports = new Map<string, Map<string, engine.HostFunction>>()

  // Define provides fns to guests as the imports of module.
  Define(
    _ctx: context.Context | null,
    module: string,
    fns: Map<string, engine.HostFunction> | null,
  ): $.GoError {
    this.imports.set(module, fns ?? new Map())
    return null
  }

  // Compile compiles a WebAssembly binary into a reusable module.
  async Compile(
    _ctx: context.Context | null,
    wasm: $.Slice<number>,
  ): Promise<[Module | null, $.GoError]> {
    try {
      // GoScript byte slices view an ArrayBuffer, never shared memory.
      const bytes = (
        wasm instanceof Uint8Array ? wasm : new Uint8Array($.asArray(wasm))
      ) as Uint8Array<ArrayBuffer>
      const compiled = await WebAssembly.compile(bytes)
      return [new Module(this.imports, compiled, readExportTypes(bytes)), null]
    } catch (err) {
      return [null, callError(err)]
    }
  }

  // Snapshotter returns the snapshotter of the host call running under ctx,
  // or null when its guest is not transformed with Asyncify.
  Snapshotter(ctx: context.Context | null): Snapshotter | null {
    const frame = ctx?.Value(frameKey) as Frame | null | undefined
    if (!frame?.inst.unwinder) {
      return null
    }
    return new Snapshotter(frame)
  }

  // Suspender returns the suspender of the host call running under ctx, or
  // null when the call does not run directly in a task.
  Suspender(ctx: context.Context | null): Suspender | null {
    const frame = ctx?.Value(frameKey) as Frame | null | undefined
    if (!frame?.task || !frame.inst.unwinder) {
      return null
    }
    return new Suspender(frame)
  }

  // Close releases the runtime.
  Close(_ctx: context.Context | null): $.GoError {
    return null
  }
}

// New creates a Runtime.
export function New(): Runtime {
  return new Runtime()
}

// Module is a compiled WebAssembly.Module.
export class Module {
  constructor(
    private readonly imports: Map<string, Map<string, engine.HostFunction>>,
    private readonly compiled: WebAssembly.Module,
    private readonly exportTypes: Map<string, FunctionType>,
  ) {}

  // Instantiate creates an instance of the module. The kernel calls the
  // guest's entry itself, so instantiation starts nothing.
  async Instantiate(
    _ctx: context.Context | null,
    _name: string,
  ): Promise<[Instance | null, $.GoError]> {
    try {
      const inst = new Instance(this.exportTypes)
      const imports: WebAssembly.Imports = {}
      for (const [module, fns] of this.imports) {
        const moduleImports: Record<string, WebAssembly.ImportValue> = {}
        for (const [name, fn] of fns) {
          moduleImports[name] = hostImport(inst, `${module}.${name}`, fn)
        }
        imports[module] = moduleImports
      }
      inst.attach(await WebAssembly.instantiate(this.compiled, imports))
      return [inst, null]
    } catch (err) {
      return [null, callError(err)]
    }
  }

  // Close releases the compiled module.
  Close(_ctx: context.Context | null): $.GoError {
    return null
  }
}

// Instance is a WebAssembly.Instance and its active guest calls.
export class Instance {
  // frames are the guest calls in progress, innermost last. A host call may
  // call into the guest again, as a signal handler does.
  readonly frames: Frame[] = []
  // unwinder suspends the guest, or is null when the guest is not
  // transformed with Asyncify.
  unwinder: Unwinder | null = null

  private exports: WebAssembly.Exports = {}
  private memory: Memory | null = null

  constructor(private readonly exportTypes: Map<string, FunctionType>) {}

  // attach binds the instantiated module and reserves the unwind region.
  attach(instance: WebAssembly.Instance): void {
    this.exports = instance.exports
    const memory = this.exports.memory
    if (memory instanceof WebAssembly.Memory) {
      this.memory = new Memory(memory)
      this.unwinder = Unwinder.attach(this.exports, memory)
    }
  }

  // frame returns the innermost guest call.
  frame(): Frame {
    const frame = this.frames.at(-1)
    if (!frame) {
      throw $.newError('host call outside a guest call')
    }
    return frame
  }

  // export returns the export name and its type, or null.
  export(name: string): { fn: WasmFunction; type: FunctionType } | null {
    const fn = this.exports[name]
    const type = this.exportTypes.get(name)
    if (typeof fn !== 'function' || !type) {
      return null
    }
    return { fn: fn as WasmFunction, type }
  }

  // Memory returns the instance's linear memory.
  Memory(): Memory | null {
    return this.memory
  }

  // ExportedFunction returns an exported function, or null.
  ExportedFunction(name: string): Function | null {
    return this.export(name) ? new Function(this, name) : null
  }

  // ExportedGlobal returns an exported global, or null.
  ExportedGlobal(name: string): Global | null {
    const global = this.exports[name]
    return global instanceof WebAssembly.Global ? new Global(global) : null
  }

  // Task returns a task that calls the export name with args, or null when
  // the guest does not export name or is not transformed with Asyncify.
  Task(name: string, args: $.Slice<bigint>): Task | null {
    if (!this.export(name) || !this.unwinder) {
      return null
    }
    const frame = new Frame(this, name, [...$.asArray(args)], true)
    return new Task(frame, null, [])
  }

  // Close stops the instance.
  Close(_ctx: context.Context | null): $.GoError {
    return null
  }
}

// Function is an exported guest function. Its calls suspend across
// asynchronous host calls.
export class Function {
  constructor(
    private readonly inst: Instance,
    private readonly name: string,
  ) {}

  // Call invokes the function.
  Call(
    ctx: context.Context | null,
    args: $.Slice<bigint>,
  ): Promise<[$.Slice<bigint>, $.GoError]> {
    return callExport(this.inst, ctx, this.name, [...$.asArray(args)], null)
  }
}

// callExport runs the export name of inst with args as a new frame of inst,
// until the guest returns. When start is set, the call first rewinds to that
// unwound stack, whose host import then returns the start's results.
async function callExport(
  inst: Instance,
  ctx: context.Context | null,
  name: string,
  args: bigint[],
  start: Rewind | null,
): Promise<[$.Slice<bigint>, $.GoError]> {
  if (!inst.export(name)) {
    return [null, $.newError(`call of missing export ${name}`)]
  }
  const frame = new Frame(inst, name, args, false)
  const [results, , err] = await runFrame(frame, ctx, start)
  return [results, err]
}

// Rewind is an unwound stack to rewind a guest call to and the results its
// host import then returns.
type Rewind = {
  stack: Uint8Array
  results: bigint[]
}

// runFrame pushes frame on its instance and calls its export until the guest
// returns, reporting true, or a host call suspends the frame's task, reporting
// false. It unwinds and rewinds the guest at each host call that awaits or
// takes a snapshot, and at each snapshot restore that targets the frame. When
// start is set, the call first rewinds to it. A frame held by a suspension
// first runs the host call it was suspended in again.
async function runFrame(
  frame: Frame,
  ctx: context.Context | null,
  start: Rewind | null,
): Promise<[$.Slice<bigint>, boolean, $.GoError]> {
  // Push the frame.
  const inst = frame.inst
  const exp = inst.export(frame.name)
  if (!exp) {
    return [null, false, $.newError(`call of missing export ${frame.name}`)]
  }
  const wasmArgs = frame.args.map((arg, i) => toWasm(arg, exp.type.params[i]))
  frame.enter(ctx)

  // rewind is the stack the next call of the export rewinds to, and unwound
  // the stack of the guest while its host call is pending.
  let rewind = start
  let unwound = frame.held
  let again = unwound !== null
  frame.held = null
  try {
    for (;;) {
      try {
        // Run the host call of a held frame again, with the guest unwound.
        if (again && unwound) {
          again = false
          frame.callAgain(unwound)
        }

        // Run the guest until it returns or unwinds, and save the stack it
        // unwound.
        if (!unwound) {
          if (rewind) {
            const { stack, results } = rewind
            rewind = null
            frame.rewind(stack, results)
          }
          const result = exp.fn(...wasmArgs)
          const capture = frame.unwound
          if (!capture) {
            return [fromWasmResults(result, exp.type.results), true, null]
          }
          frame.unwound = null
          unwound = inst.unwinder!.stopUnwind()
          capture.complete(unwound)
        }

        // Finish the host call. One that suspended the task leaves the
        // guest unwound, and its stack with the frame.
        const stack = unwound
        unwound = null
        const results = await frame.pending
        if (frame.suspend) {
          frame.suspend = false
          if (frame.capture?.wanted) {
            throw errSuspendedCapture
          }
          frame.held = stack
          return [null, false, null]
        }
        frame.call = null
        rewind = { stack, results }
      } catch (err) {
        // A restore targeting this call rewinds to its snapshot. Any other
        // failure ends the call, with its host call left to finish alone.
        frame.abandon()
        unwound = null
        if (!(err instanceof Restore) || err.frame !== frame) {
          if (err instanceof Restore && inst.frames.includes(err.frame)) {
            throw err
          }
          return [null, false, callError(err)]
        }
        rewind = { stack: err.stack, results: err.results }
      }
    }
  } finally {
    inst.frames.pop()
  }
}

// HostCall is a host call a frame can run again: its function, its
// arguments and its result types.
type HostCall = {
  name: string
  call: NonNullable<engine.HostFunction['Call']>
  args: bigint[]
  results: number[]
}

// Frame is one guest call in progress, or the call of a task between its
// resumes.
class Frame {
  // ctx is the call's context, through which its host calls find it.
  ctx: context.Context | null = null
  // depth is the frame's index in the instance's frames.
  depth = 0
  // capture is the state of the host call running in this frame.
  capture: Capture | null = null
  // unwound is the capture of a host call the guest is unwinding from.
  unwound: Capture | null = null
  // call is the host call the guest unwound from, until it rewinds.
  call: HostCall | null = null
  // pending settles to the stack of the host call the guest unwound from.
  pending: bigint[] | Promise<bigint[]> = []
  // rewinding records that the guest is rewinding to a host import, which
  // then returns resume.
  rewinding = false
  resume: bigint[] = []
  // suspend is set by a host call that suspends the frame's task.
  suspend = false
  // held is the unwound stack of a suspended task, or null.
  held: Uint8Array | null = null

  constructor(
    readonly inst: Instance,
    // name and args are the export the call runs and its arguments.
    // A rewind and a fork call the export again.
    readonly name: string,
    readonly args: bigint[],
    // task records whether the frame is the call of a task, which a host
    // call can suspend.
    readonly task: boolean,
  ) {}

  // enter pushes the frame on its instance as a guest call under ctx.
  enter(ctx: context.Context | null): void {
    this.ctx = context.WithValue(ctx, frameKey, this)
    this.depth = this.inst.frames.length
    this.inst.frames.push(this)
  }

  // rewind starts rewinding the guest to the host import of stack, which
  // then returns results. The caller then calls the export again.
  rewind(stack: Uint8Array, results: bigint[]): void {
    this.inst.unwinder!.startRewind(stack)
    this.rewinding = true
    this.resume = results
  }

  // start runs the host call hc in the frame and returns its results, or a
  // promise of them when the call awaits.
  start(hc: HostCall): bigint[] | Promise<bigint[]> {
    // Stop a guest whose call context ended. A blocked host call returns
    // once the context ends, so the guest stops at its next host call.
    const ctxErr = this.ctx!.Err()
    if (ctxErr) {
      throw ctxErr
    }

    // Run the call on a stack of its arguments.
    const stack = Array.from(
      { length: Math.max(hc.args.length, hc.results.length) },
      (_, i) => hc.args[i] ?? 0n,
    )
    const err = hc.call(this.ctx, this.inst, stack) as
      | $.GoError
      | Promise<$.GoError>
    if (isPromise(err)) {
      return err.then((err) => {
        if (err) {
          throw err
        }
        return stack
      })
    }
    if (err) {
      throw err
    }
    return stack
  }

  // callAgain runs the host call a suspension held the frame in again. The
  // guest stays unwound with stack, which a snapshot the call takes captures.
  callAgain(stack: Uint8Array): void {
    const capture = new Capture(this.depth, this.name, this.args)
    capture.complete(stack)
    this.capture = capture
    this.pending = this.start(this.call!)
  }

  // abandon ends the captures of a guest call that failed, so a fork waiting
  // to resume from one fails too. A host call still pending finishes alone.
  abandon(): void {
    this.capture?.complete(null)
    this.unwound?.complete(null)
    this.capture = null
    this.unwound = null
    this.call = null
    this.suspend = false
    this.rewinding = false
    void Promise.resolve(this.pending).catch(() => {})
    this.pending = []
  }
}

// Capture is the guest stack unwound at one host call.
class Capture {
  // wanted reports that a snapshot needs the stack, so the guest unwinds
  // even when the host call finishes at once.
  wanted = false
  // stack is the unwound stack, or null before the guest unwinds.
  stack: Uint8Array | null = null
  // done settles once stack is set, or once the guest call failed without
  // completing the capture.
  readonly done: Promise<void>
  private settle: () => void = () => {}

  constructor(
    // depth, name and args are those of the frame the host call ran in.
    readonly depth: number,
    readonly name: string,
    readonly args: bigint[],
  ) {
    this.done = new Promise((resolve) => {
      this.settle = resolve
    })
  }

  // complete records the unwound stack, or null when the guest call failed
  // first.
  complete(stack: Uint8Array | null): void {
    this.stack ??= stack
    this.settle()
  }
}

// hostImport adapts a kernel host function to a WebAssembly import of inst.
function hostImport(
  inst: Instance,
  name: string,
  fn: engine.HostFunction,
): (...args: WasmValue[]) => WasmValue | WasmValue[] | undefined {
  const params = $.asArray(fn.Params)
  const results = $.asArray(fn.Results)
  const call = fn.Call
  return (...args) => {
    // A rewinding guest re-enters the import it unwound from, which returns
    // the results of the finished host call.
    const frame = inst.frame()
    if (frame.rewinding) {
      inst.unwinder!.stopRewind()
      frame.rewinding = false
      const stack = frame.resume
      frame.resume = []
      return toWasmResults(stack, results)
    }

    // Run the host call.
    if (!call) {
      throw $.newError(`${name} has no host function`)
    }
    const hc: HostCall = {
      name,
      call,
      args: args.map((arg, i) => fromWasm(arg, params[i])),
      results,
    }
    const capture = new Capture(frame.depth, frame.name, frame.args)
    frame.capture = capture
    const stack = frame.start(hc)

    // Unwind to await the call, to capture the stack for a snapshot or to
    // suspend the task.
    if (isPromise(stack) || capture.wanted || frame.suspend) {
      frame.pending = stack
      return unwind(inst, frame, capture, hc)
    }
    return toWasmResults(stack, results)
  }
}

// unwind starts unwinding the guest from the host import of hc and returns
// the placeholder results the unwinding guest ignores.
function unwind(
  inst: Instance,
  frame: Frame,
  capture: Capture,
  hc: HostCall,
): WasmValue | WasmValue[] | undefined {
  if (!inst.unwinder) {
    void Promise.resolve(frame.pending).catch(() => {})
    throw $.newError(
      `${hc.name} must suspend the program, which needs wasm-opt --asyncify`,
    )
  }
  inst.unwinder.startUnwind()
  frame.unwound = capture
  frame.call = hc
  return toWasmResults([], hc.results)
}

// Snapshotter captures the state of the host call running in a frame.
class Snapshotter {
  constructor(private readonly frame: Frame) {}

  // Snapshot captures the call stack of the running host call.
  Snapshot(): Snapshot {
    const capture = this.frame.capture!
    capture.wanted = true
    return new Snapshot(capture)
  }
}

// Snapshot is the guest stack of one host call.
class Snapshot {
  constructor(private readonly capture: Capture) {}

  // Restore resumes the guest call running under ctx at the capture,
  // returning returnValues from the host function that took the capture.
  // Restore does not return: the thrown Restore unwinds to the call of the
  // frame at the capture's depth.
  Restore(ctx: context.Context | null, returnValues: $.Slice<bigint>): void {
    const frame = ctx?.Value(frameKey) as Frame | null | undefined
    const target = frame?.inst.frames[this.capture.depth]
    if (!target) {
      throw $.newError('restore outside the guest call of its snapshot')
    }
    const stack = this.capture.stack
    if (!stack) {
      throw $.newError('restore of a snapshot the guest has not unwound to')
    }
    throw new Restore(target, stack, [...$.asArray(returnValues)])
  }

  // Resume runs the captured guest call in inst, a fork of the instance the
  // capture was taken in, as if the host function that took the capture
  // returned returnValues. It waits for the capture and returns when the call
  // does.
  async Resume(
    ctx: context.Context | null,
    inst: engine.Instance | null,
    returnValues: $.Slice<bigint>,
  ): Promise<[$.Slice<bigint>, $.GoError]> {
    // Wait for the capture.
    const capture = this.capture
    await capture.done
    if (!capture.stack) {
      return [null, errNotUnwound]
    }

    // Rewind a new outermost frame of inst to the captured stack.
    if (
      !(inst instanceof Instance) ||
      !inst.unwinder ||
      capture.depth !== inst.frames.length
    ) {
      return [
        null,
        $.newError("resume outside a fork of the snapshot's instance"),
      ]
    }
    return callExport(inst, ctx, capture.name, capture.args, {
      stack: capture.stack,
      results: [...$.asArray(returnValues)],
    })
  }

  // Task returns a task of inst, a fork of the instance the capture was
  // taken in, that runs the captured guest call from the capture.
  Task(
    inst: engine.Instance | null,
    returnValues: $.Slice<bigint>,
  ): [Task | null, $.GoError] {
    // Find the captured export in the fork.
    const capture = this.capture
    if (!(inst instanceof Instance) || !inst.unwinder || capture.depth !== 0) {
      return [
        null,
        $.newError("task outside a fork of the snapshot's instance"),
      ]
    }
    if (!inst.export(capture.name)) {
      return [null, $.newError(`task of missing export ${capture.name}`)]
    }

    // Start the task at the capture.
    const frame = new Frame(inst, capture.name, capture.args, true)
    return [new Task(frame, capture, [...$.asArray(returnValues)]), null]
  }
}

// Task is a guest call that host calls can suspend. Its frame lives as long
// as the call and is on its instance only while the task runs.
class Task {
  // over is set once the call returned or failed.
  private over = false

  constructor(
    private readonly frame: Frame,
    // start is the capture the first Resume rewinds to, whose host import
    // then returns results. It is null for a task that starts at its export.
    private start: Capture | null,
    private readonly results: bigint[],
  ) {}

  // Resume runs the call until it returns or a host call suspends it, and
  // reports true when it returned.
  async Resume(
    ctx: context.Context | null,
  ): Promise<[$.Slice<bigint>, boolean, $.GoError]> {
    // A task runs as the outermost guest call of its instance.
    const frame = this.frame
    if (this.over) {
      return [null, false, errTaskOver]
    }
    if (frame.inst.frames.length !== 0) {
      return [null, false, errTaskNested]
    }

    // Wait for the capture a fork's first resume rewinds to.
    let rewind: Rewind | null = null
    const capture = this.start
    if (capture) {
      this.start = null
      await capture.done
      if (!capture.stack) {
        this.over = true
        return [null, false, errNotUnwound]
      }
      rewind = { stack: capture.stack, results: this.results }
    }

    // Run the call.
    const [results, done, err] = await runFrame(frame, ctx, rewind)
    this.over = done || err !== null
    return [results, done, err]
  }
}

// Suspender suspends the task of the host call running in a frame.
class Suspender {
  constructor(private readonly frame: Frame) {}

  // Suspend makes the task's Resume return once the running host call
  // returns.
  Suspend(): void {
    this.frame.suspend = true
  }
}

// Restore carries a snapshot restore to the Function.Call of its frame.
class Restore {
  constructor(
    readonly frame: Frame,
    readonly stack: Uint8Array,
    readonly results: bigint[],
  ) {}
}

// Global is an exported guest global.
class Global {
  // mutable records whether the guest can change the global.
  private readonly mutable: boolean

  constructor(private readonly global: WebAssembly.Global) {
    this.mutable = isMutable(global)
  }

  // Get returns the current value.
  Get(): bigint {
    const value = this.global.value as number | bigint
    return typeof value === 'bigint'
      ? BigInt.asUintN(64, value)
      : BigInt(value >>> 0)
  }

  // Set changes the value. Set has no effect on an immutable global.
  Set(val: bigint): void {
    if (!this.mutable) {
      return
    }
    this.global.value =
      typeof this.global.value === 'bigint'
        ? BigInt.asIntN(64, val)
        : Number(BigInt.asIntN(32, val))
  }

  // Mutable reports whether Set changes the value.
  Mutable(): boolean {
    return this.mutable
  }
}

// isMutable reports whether global is mutable. WebAssembly.Global does not
// say, but assigning to an immutable one throws.
function isMutable(global: WebAssembly.Global): boolean {
  try {
    const value: unknown = global.value
    global.value = value
    return true
  } catch {
    return false
  }
}

// Memory is a guest's linear memory. Each access reports false when it falls
// outside the memory.
class Memory {
  constructor(private readonly mem: WebAssembly.Memory) {}

  // Read returns length bytes at offset, aliasing guest memory.
  Read(offset: number, length: number): [$.Slice<number>, boolean] {
    if (offset + length > this.mem.buffer.byteLength) {
      return [null, false]
    }
    return [new Uint8Array(this.mem.buffer, offset, length), true]
  }

  // ReadByteAt returns the byte at offset.
  ReadByteAt(offset: number): [number, boolean] {
    if (offset >= this.mem.buffer.byteLength) {
      return [0, false]
    }
    return [new Uint8Array(this.mem.buffer)[offset], true]
  }

  // ReadUint32Le returns the little-endian uint32 at offset.
  ReadUint32Le(offset: number): [number, boolean] {
    if (offset + 4 > this.mem.buffer.byteLength) {
      return [0, false]
    }
    return [new DataView(this.mem.buffer).getUint32(offset, true), true]
  }

  // ReadUint64Le returns the little-endian uint64 at offset.
  ReadUint64Le(offset: number): [bigint, boolean] {
    if (offset + 8 > this.mem.buffer.byteLength) {
      return [0n, false]
    }
    return [new DataView(this.mem.buffer).getBigUint64(offset, true), true]
  }

  // Write copies data to offset.
  Write(offset: number, data: $.Slice<number>): boolean {
    const bytes =
      data instanceof Uint8Array ? data : new Uint8Array($.asArray(data))
    if (offset + bytes.length > this.mem.buffer.byteLength) {
      return false
    }
    new Uint8Array(this.mem.buffer, offset, bytes.length).set(bytes)
    return true
  }

  // WriteByteAt writes one byte at offset.
  WriteByteAt(offset: number, val: number): boolean {
    if (offset >= this.mem.buffer.byteLength) {
      return false
    }
    new Uint8Array(this.mem.buffer)[offset] = val
    return true
  }

  // WriteUint32Le writes a little-endian uint32 at offset.
  WriteUint32Le(offset: number, val: number): boolean {
    if (offset + 4 > this.mem.buffer.byteLength) {
      return false
    }
    new DataView(this.mem.buffer).setUint32(offset, val, true)
    return true
  }

  // WriteUint64Le writes a little-endian uint64 at offset.
  WriteUint64Le(offset: number, val: bigint): boolean {
    if (offset + 8 > this.mem.buffer.byteLength) {
      return false
    }
    new DataView(this.mem.buffer).setBigUint64(offset, val, true)
    return true
  }

  // Size returns the memory size in bytes.
  Size(): number {
    return this.mem.buffer.byteLength
  }

  // Grow adds pages and returns the previous size in pages.
  Grow(pages: number): [number, boolean] {
    try {
      return [this.mem.grow(pages), true]
    } catch {
      return [0, false]
    }
  }
}

// WasmValue is a WebAssembly value as JavaScript passes it.
type WasmValue = number | bigint

// WasmFunction is an exported WebAssembly function.
type WasmFunction = (...args: WasmValue[]) => unknown

// FunctionType is a function's parameter and result types, in their binary
// encoding.
type FunctionType = {
  params: number[]
  results: number[]
}

// i32, i64, f32 and f64 are value types in their binary encoding.
const i32 = 0x7f
const i64 = 0x7e
const f32 = 0x7d
const f64 = 0x7c

// fromWasm converts a WebAssembly value to its uint64 stack encoding.
function fromWasm(value: WasmValue, type: number): bigint {
  switch (type) {
    case i32:
      return BigInt((value as number) >>> 0)
    case i64:
      return BigInt.asUintN(64, value as bigint)
    case f32: {
      const view = new DataView(new ArrayBuffer(4))
      view.setFloat32(0, value as number, true)
      return BigInt(view.getUint32(0, true))
    }
    case f64: {
      const view = new DataView(new ArrayBuffer(8))
      view.setFloat64(0, value as number, true)
      return view.getBigUint64(0, true)
    }
    default:
      throw $.newError(
        `unsupported WebAssembly value type 0x${type.toString(16)}`,
      )
  }
}

// toWasm converts a uint64 stack value to a WebAssembly value of type.
function toWasm(value: bigint, type: number): WasmValue {
  switch (type) {
    case i32:
      return Number(BigInt.asIntN(32, value))
    case i64:
      return BigInt.asIntN(64, value)
    case f32: {
      const view = new DataView(new ArrayBuffer(4))
      view.setUint32(0, Number(BigInt.asUintN(32, value)), true)
      return view.getFloat32(0, true)
    }
    case f64: {
      const view = new DataView(new ArrayBuffer(8))
      view.setBigUint64(0, BigInt.asUintN(64, value), true)
      return view.getFloat64(0, true)
    }
    default:
      throw $.newError(
        `unsupported WebAssembly value type 0x${type.toString(16)}`,
      )
  }
}

// toWasmResults converts the leading stack values to an import's results.
function toWasmResults(
  stack: bigint[],
  types: number[],
): WasmValue | WasmValue[] | undefined {
  const values = types.map((type, i) => toWasm(stack[i] ?? 0n, type))
  return values.length > 1 ? values : values[0]
}

// fromWasmResults converts an export's results to stack values.
function fromWasmResults(result: unknown, types: number[]): $.Slice<bigint> {
  if (types.length === 0) {
    return null
  }
  const values = types.length === 1 ? [result] : (result as WasmValue[])
  return values.map((value, i) => fromWasm(value as WasmValue, types[i]))
}

// callError converts what a guest call threw to its Go error. A Go panic in a
// host call, such as the one that ends a process, yields the panic's error.
function callError(err: unknown): $.GoError {
  if (err instanceof $.GoPanic) {
    $.recovered(err)
    err = err.value
  }
  if (isGoError(err)) {
    return err
  }
  return err instanceof Error ? $.toGoError(err) : $.newError(String(err))
}

// isGoError reports whether value implements the Go error interface.
function isGoError(value: unknown): value is Exclude<$.GoError, null> {
  return (
    typeof value === 'object' &&
    value !== null &&
    typeof (value as { Error?: unknown }).Error === 'function'
  )
}

// isPromise reports whether value is a promise.
function isPromise<T>(value: T | Promise<T>): value is Promise<T> {
  return (
    typeof value === 'object' &&
    value !== null &&
    typeof (value as { then?: unknown }).then === 'function'
  )
}

// readExportTypes reads the type of each exported function of a module.
function readExportTypes(bytes: Uint8Array): Map<string, FunctionType> {
  const types: FunctionType[] = []
  const funcTypes: number[] = []
  const exports = new Map<string, number>()
  const reader = new WasmReader(bytes, 8)
  while (!reader.done()) {
    const id = reader.byte()
    const section = reader.section()
    switch (id) {
      case 1:
        section.vector(() => {
          section.byte()
          types.push({
            params: section.vector(() => section.byte()),
            results: section.vector(() => section.byte()),
          })
        })
        break
      case 2:
        section.vector(() => {
          section.name()
          section.name()
          const kind = section.byte()
          if (kind === 0) {
            funcTypes.push(section.uint())
          } else {
            section.skipImport(kind)
          }
        })
        break
      case 3:
        funcTypes.push(...section.vector(() => section.uint()))
        break
      case 7:
        section.vector(() => {
          const name = section.name()
          const kind = section.byte()
          const index = section.uint()
          if (kind === 0) {
            exports.set(name, index)
          }
        })
        break
    }
  }

  const exportTypes = new Map<string, FunctionType>()
  for (const [name, index] of exports) {
    exportTypes.set(name, types[funcTypes[index]])
  }
  return exportTypes
}

// WasmReader reads the binary encoding of a WebAssembly module.
class WasmReader {
  constructor(
    private readonly bytes: Uint8Array,
    private offset = 0,
  ) {}

  // done reports whether every byte has been read.
  done(): boolean {
    return this.offset >= this.bytes.length
  }

  // byte reads one byte.
  byte(): number {
    if (this.offset >= this.bytes.length) {
      throw $.newError('unexpected end of the WebAssembly module')
    }
    return this.bytes[this.offset++]
  }

  // uint reads an unsigned LEB128 integer.
  uint(): number {
    let value = 0
    for (let shift = 0; ; shift += 7) {
      const b = this.byte()
      value += (b & 0x7f) * 2 ** shift
      if ((b & 0x80) === 0) {
        return value
      }
    }
  }

  // name reads a length-prefixed UTF-8 name.
  name(): string {
    const length = this.uint()
    const start = this.offset
    this.offset += length
    return new TextDecoder().decode(this.bytes.subarray(start, this.offset))
  }

  // vector reads a count and that many items.
  vector<T>(read: () => T): T[] {
    return Array.from({ length: this.uint() }, read)
  }

  // section reads a section's size and returns a reader over its contents.
  section(): WasmReader {
    const length = this.uint()
    const start = this.offset
    this.offset += length
    return new WasmReader(this.bytes.subarray(start, this.offset))
  }

  // skipImport skips the description of a table, memory or global import.
  skipImport(kind: number): void {
    switch (kind) {
      case 1:
        this.byte()
        this.skipLimits()
        return
      case 2:
        this.skipLimits()
        return
      case 3:
        this.byte()
        this.byte()
        return
      default:
        throw $.newError(`unsupported WebAssembly import kind ${kind}`)
    }
  }

  // skipLimits skips a table or memory's limits.
  private skipLimits(): void {
    const flags = this.uint()
    this.uint()
    if ((flags & 1) !== 0) {
      this.uint()
    }
  }
}
