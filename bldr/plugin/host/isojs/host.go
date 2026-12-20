//go:build !goscript

package plugin_host_isojs

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"fmt"
	"io"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/isojs/engine"
	"github.com/aperturerobotics/isojs/vm"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	plugin "github.com/s4wave/spacewave/bldr/plugin"
	plugin_host "github.com/s4wave/spacewave/bldr/plugin/host"
	host_controller "github.com/s4wave/spacewave/bldr/plugin/host/controller"
	bldr_exec "github.com/s4wave/spacewave/bldr/util/exec"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	"github.com/s4wave/spacewave/net/util/randstring"
	bifrost_rwc "github.com/s4wave/spacewave/net/util/rwc"
	"github.com/sirupsen/logrus"
)

//go:embed plugin-isojs.esm.js
var pluginIsojsBoot string

// ControllerID is the isojs host controller ID.
const ControllerID = "bldr/plugin/host/isojs"

// Controller is the plugin host controller type.
type Controller = host_controller.Controller

// Version is the version of this controller.
var Version = controller.MustParseVersion("0.0.1")

const (
	// BootScriptPath is the virtual ES module path of the plugin boot harness.
	BootScriptPath = "/boot/plugin-isojs.esm.js"
	// DistFsMount is the virtual mount path for plugin dist files.
	DistFsMount = "/dist"
	// AssetsFsMount is the virtual mount path for plugin asset files.
	AssetsFsMount = "/assets"
	// WebPkgsMount is the virtual mount path for plugin web packages.
	WebPkgsMount = "/b/pkg"

	fdStdin   = 0
	fdDevOut  = 3
	fdUrandom = 4
)

// IsoJsHost implements plugin_host.PluginHost using pure-Go IsoJS.
type IsoJsHost struct {
	b                bus.Bus
	le               *logrus.Entry
	pluginPlatformID string
	maxHeapBytes     uint64
	surface          plugin.HostSurfaceSelector
}

// SetHostSurface selects the surface the host starts plugins for.
func (h *IsoJsHost) SetHostSurface(surface plugin.PluginHostSurface) {
	h.surface.Set(surface)
}

// NewIsoJsHost constructs a new pure-Go IsoJsHost.
func NewIsoJsHost(b bus.Bus, le *logrus.Entry, maxHeapBytes uint64) *IsoJsHost {
	if maxHeapBytes == 0 {
		maxHeapBytes = DefaultMaxHeapBytes
	}
	return &IsoJsHost{
		b:                b,
		le:               le,
		pluginPlatformID: bldr_platform.NewJsPlatform().GetPlatformID(),
		maxHeapBytes:     maxHeapBytes,
	}
}

// NewIsoJsHostController constructs the IsoJsHost and its PluginHost controller.
func NewIsoJsHostController(
	le *logrus.Entry,
	b bus.Bus,
	c *Config,
) (*host_controller.Controller, *IsoJsHost, error) {
	if err := c.Validate(); err != nil {
		return nil, nil, err
	}
	pluginHost := NewIsoJsHost(b, le, c.GetMaxHeapBytes())
	hctrl := host_controller.NewController(
		le,
		b,
		controller.NewInfo(ControllerID, Version, "pure-Go IsoJS JavaScript plugin host"),
		pluginHost,
	)
	return hctrl, pluginHost, nil
}

// Execute satisfies plugin_host.PluginHost; IsoJsHost needs no background loop.
func (h *IsoJsHost) Execute(ctx context.Context) error {
	return nil
}

// GetPlatformId returns the JS plugin platform ID.
func (h *IsoJsHost) GetPlatformId() string {
	return h.pluginPlatformID
}

// ExecutePlugin runs one JS plugin instance inside an isolated IsoJS session.
func (h *IsoJsHost) ExecutePlugin(
	ctx context.Context,
	pluginID, instanceKey, _, manifestRoot, entrypoint string,
	pluginDist, pluginAssets *unixfs.FSHandle,
	hostMux srpc.Mux,
	rpcInit plugin_host.PluginRpcInitCb,
) (retErr error) {
	// Convert any unexpected IsoJS interpreter panic into a plugin-scoped error
	// so a misbehaving plugin cannot crash the host Go process.
	defer func() {
		if r := recover(); r != nil {
			retErr = errors.Errorf("isojs plugin panic: %v", r)
		}
	}()

	// Restrict entrypoints to JavaScript modules.
	if !strings.HasSuffix(entrypoint, ".mjs") && !strings.HasSuffix(entrypoint, ".js") {
		return errors.Errorf("entrypoint must have a .mjs or .js extension: %q", entrypoint)
	}

	// Verify the entrypoint exists and is a regular file.
	entrypoint = filepath.Clean(entrypoint)
	entrypointHandle, _, err := pluginDist.LookupPath(ctx, entrypoint)
	if err != nil {
		return errors.Wrapf(err, "entrypoint at %s", entrypoint)
	}
	entrypointFi, err := entrypointHandle.GetFileInfo(ctx)
	entrypointHandle.Release()
	if err != nil {
		return errors.Wrap(err, "entrypoint")
	}
	if !entrypointFi.Mode().IsRegular() {
		return errors.Errorf("entrypoint must be an executable regular file: %s", entrypointFi.Mode().String())
	}

	// Encode plugin start metadata for the boot harness environment.
	pluginInstanceID := randstring.RandomIdentifier(4)
	pluginStartInfo := h.surface.NewStartInfo(pluginInstanceID, pluginID, instanceKey, manifestRoot)
	pluginStartInfoJSON, err := pluginStartInfo.MarshalJSON()
	if err != nil {
		return err
	}
	pluginStartInfoB64 := base64.StdEncoding.EncodeToString(pluginStartInfoJSON)

	// Mount the RPC service controller for this plugin instance.
	baseControllerID := ControllerID + "/" + pluginID
	rpcServiceControllerID := baseControllerID + "/rpc-host"
	var hostInvoker srpc.Invoker = hostMux
	rpcServiceCtrl := bifrost_rpc.NewRpcServiceController(
		controller.NewInfo(rpcServiceControllerID, Version, "rpc host for isojs plugin"),
		func(ctx context.Context, released func()) (srpc.Invoker, func(), error) {
			return hostInvoker, nil, nil
		},
		nil,
		false,
		nil,
		nil,
		regexp.MustCompile("^"+regexp.QuoteMeta("isojs/"+pluginInstanceID)+"$"),
	)
	relRpcServiceCtrl, err := h.b.AddController(ctx, rpcServiceCtrl, nil)
	if err != nil {
		return err
	}
	defer relRpcServiceCtrl()

	// Scope logging and cancellation to this plugin run.
	le := h.le.WithFields(logrus.Fields{
		"plugin-instance-id": pluginInstanceID,
		"plugin-id":          pluginID,
	})

	// Create a child context so stream errors stop the run cleanly.
	ctx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	// Build scoped read-only filesystems for /dist, /assets, and /b/pkg.
	pluginDistFS := unixfs_iofs.NewFS(ctx, pluginDist)
	var pluginAssetsFS fs.FS
	var pluginWebPkgsFS fs.FS
	if pluginAssets != nil {
		pluginAssetsFS = unixfs_iofs.NewFS(ctx, pluginAssets)
		if info, statErr := fs.Stat(pluginAssetsFS, plugin.PluginAssetsWebPkgsDir); statErr == nil && info.IsDir() {
			sub, subErr := fs.Sub(pluginAssetsFS, plugin.PluginAssetsWebPkgsDir)
			if subErr != nil {
				return errors.Wrap(subErr, "sub project plugin web packages")
			}
			pluginWebPkgsFS = sub
		}
	}

	// Wire bidirectional yamux pipes between the Go host and the IsoJS plugin.
	stdinRead, stdinWrite := io.Pipe()
	outRead, outWrite := io.Pipe()
	defer stdinRead.Close()
	defer stdinWrite.Close()
	defer outRead.Close()
	defer outWrite.Close()

	// Start the yamux client over the host pipes.
	localRwc := bifrost_rwc.NewReadWriteCloser(outRead, stdinWrite)
	yamuxConf := srpc.NewYamuxConfig()
	yamuxConf.EnableKeepAlive = false
	yamuxConf.MaxMessageSize = 32 * 1024

	// Connect yamux and publish the plugin RPC client.
	muxedConn, err := srpc.NewMuxedConnWithRwc(ctx, localRwc, true, yamuxConf)
	if err != nil {
		return err
	}
	defer muxedConn.Close()

	// Hand the RPC client to the scheduler before booting JS.
	pluginRpcClient := srpc.NewClient(srpc.NewOpenStreamWithMuxedConn(muxedConn))
	if err := rpcInit(pluginRpcClient); err != nil {
		return err
	}

	// Serve host RPC calls from the plugin. A stream error while the run is
	// live is a stop cause and cancels the run.
	var stop stopCause
	var producers sync.WaitGroup
	producers.Go(func() {
		err := plugin_host.AcceptHostCalls(ctx, muxedConn, hostMux, &producers)
		if ctx.Err() == nil {
			stop.set(err)
			cancelRun()
		}
	})

	// Stop after the event loop returned: cancel every call context, close
	// the transport and pipes so blocked reads and writes fail, and join the
	// accept loop, its call handlers and the stdin pump (IsoJsInvocation.tla).
	defer func() {
		// Unblock every producer, then join them.
		cancelRun()
		_ = muxedConn.Close()
		_ = stdinWrite.Close()
		_ = outRead.Close()
		producers.Wait()
	}()

	// Capture stdout/stderr logs and last stderr line for diagnostics.
	stdout := bldr_exec.NewLogWriter(le, logrus.DebugLevel)
	defer stdout.Flush()
	stderrLog := bldr_exec.NewLogWriter(le, logrus.WarnLevel)
	defer stderrLog.Flush()
	stderr := &lastLineWriter{w: stderrLog}

	// Build isolated IsoJS session with memory cap and GC enabled.
	heapCap := h.maxHeapBytes
	sess := engine.NewSessionWithConfig(engine.SessionConfig{
		Stdout:               stdout,
		Stderr:               stderr,
		DefineGlobalThis:     true,
		AllowDynamicFunction: true,
		Limits: vm.Limits{
			MaxHeapBytes:              &heapCap,
			Collect:                   true,
			AllowCircular:             true,
			AllowFunctionConstructors: true,
		},
		ModuleResolver: buildPluginResolver(pluginDistFS, pluginAssetsFS, pluginWebPkgsFS),
	})

	// Wire the plugin runtime environment and host globals.
	scriptPath := path.Join(DistFsMount, entrypoint)
	rt := newPluginRuntime(ctx, sess, map[string]string{
		"BLDR_SCRIPT_PATH":       scriptPath,
		"BLDR_PLUGIN_START_INFO": pluginStartInfoB64,
	}, stdout, stderr, outWrite)
	defer rt.close()

	// Pump incoming yamux bytes from stdinRead into rt.stdinCh.
	producers.Go(func() {
		buf := make([]byte, 32*1024)
		for {
			n, readErr := stdinRead.Read(buf)
			if n > 0 {
				chunk := make([]byte, n)
				copy(chunk, buf[:n])
				select {
				case rt.stdinCh <- chunk:
				case <-ctx.Done():
					return
				case <-rt.doneCh:
					return
				}
			}
			if readErr != nil {
				close(rt.stdinCh)
				return
			}
		}
	})

	// Interrupt IsoJS immediately if ctx cancels.
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case <-ctx.Done():
			sess.Interrupt()
		case <-rt.doneCh:
		}
	}()
	defer func() {
		rt.close()
		<-watcherDone
	}()

	// Boot the plugin by importing the embedded ES module boot harness.
	// A stream error latched first keeps its cause.
	if _, err := sess.ImportModule(ctx, BootScriptPath); err != nil {
		stop.set(runResult(ctx, "isojs boot", err, stderr))
		return stop.err
	}

	// Run the event loop until exit, error, EOF, or context cancellation.
	stop.set(runResult(ctx, "isojs event loop", rt.runEventLoop(ctx), stderr))
	return stop.err
}

// buildPluginResolver creates a strictly scoped read-only ES module resolver
// serving only BootScriptPath, /dist/*, /assets/*, and /b/pkg/*.
func buildPluginResolver(distFS, assetsFS, webPkgsFS fs.FS) engine.ModuleResolver {
	return func(referrer, specifier string) (engine.ModuleSource, error) {
		// Resolve relative specifiers and serve only allowed virtual mounts.
		resolved := engine.ResolvePathSpecifier(referrer, specifier)
		if resolved == BootScriptPath {
			return engine.ModuleSource{ID: BootScriptPath, Source: pluginIsojsBoot}, nil
		}
		if strings.HasPrefix(resolved, DistFsMount+"/") {
			rel := strings.TrimPrefix(resolved, DistFsMount+"/")
			if !fs.ValidPath(rel) {
				return engine.ModuleSource{}, fmt.Errorf("invalid dist module path: %q", specifier)
			}
			data, err := fs.ReadFile(distFS, rel)
			if err != nil {
				return engine.ModuleSource{}, err
			}
			return engine.ModuleSource{ID: resolved, Source: string(data)}, nil
		}
		if assetsFS != nil && strings.HasPrefix(resolved, AssetsFsMount+"/") {
			rel := strings.TrimPrefix(resolved, AssetsFsMount+"/")
			if !fs.ValidPath(rel) {
				return engine.ModuleSource{}, fmt.Errorf("invalid assets module path: %q", specifier)
			}
			data, err := fs.ReadFile(assetsFS, rel)
			if err != nil {
				return engine.ModuleSource{}, err
			}
			return engine.ModuleSource{ID: resolved, Source: string(data)}, nil
		}
		if webPkgsFS != nil && strings.HasPrefix(resolved, WebPkgsMount+"/") {
			rel := strings.TrimPrefix(resolved, WebPkgsMount+"/")
			if !fs.ValidPath(rel) {
				return engine.ModuleSource{}, fmt.Errorf("invalid web pkg module path: %q", specifier)
			}
			data, err := fs.ReadFile(webPkgsFS, rel)
			if err != nil {
				return engine.ModuleSource{}, err
			}
			return engine.ModuleSource{ID: resolved, Source: string(data)}, nil
		}
		return engine.ModuleSource{}, fmt.Errorf("module %q (resolved %q) is outside allowed plugin mounts", specifier, resolved)
	}
}

type timerEntry struct {
	id       int64
	fn       vm.Value
	interval time.Duration
	timer    *time.Timer
	canceled bool
}

type pluginRuntime struct {
	ctx      context.Context
	sess     *engine.Session
	env      map[string]string
	stdout   io.Writer
	stderr   io.Writer
	outWrite io.Writer

	stdinCh      chan []byte
	stdinPending []byte
	stdinHandler vm.Value

	timerMu     sync.Mutex
	nextTimerID int64
	timers      map[int64]*timerEntry
	timerFireCh chan int64

	exitOnce sync.Once
	exitCode int
	exited   bool
	exitCh   chan struct{}

	closeOnce sync.Once
	doneCh    chan struct{}
}

func newPluginRuntime(
	ctx context.Context,
	sess *engine.Session,
	env map[string]string,
	stdout, stderr, outWrite io.Writer,
) *pluginRuntime {
	rt := &pluginRuntime{
		ctx:         ctx,
		sess:        sess,
		env:         env,
		stdout:      stdout,
		stderr:      stderr,
		outWrite:    outWrite,
		stdinCh:     make(chan []byte, 64),
		timers:      make(map[int64]*timerEntry),
		timerFireCh: make(chan int64, 64),
		exitCh:      make(chan struct{}),
		doneCh:      make(chan struct{}),
	}
	sess.VM().AddRoots(rt.roots)
	rt.installGlobals()
	return rt
}

func (rt *pluginRuntime) roots(visit func(vm.Value)) {
	if rt.stdinHandler.Kind != vm.KindUndef {
		visit(rt.stdinHandler)
	}
	rt.timerMu.Lock()
	for _, te := range rt.timers {
		if !te.canceled && te.fn.Kind != vm.KindUndef {
			visit(te.fn)
		}
	}
	rt.timerMu.Unlock()
}

func (rt *pluginRuntime) close() {
	rt.closeOnce.Do(func() {
		close(rt.doneCh)
		rt.timerMu.Lock()
		for id, te := range rt.timers {
			te.canceled = true
			if te.timer != nil {
				te.timer.Stop()
			}
			delete(rt.timers, id)
		}
		rt.timerMu.Unlock()
	})
}

func (rt *pluginRuntime) installGlobals() {
	// Resolve or create globalThis on the session VM.
	v := rt.sess.VM()
	gt := rt.sess.VM().GetGlobal("globalThis")
	if gt.Kind != vm.KindObj {
		gt = vm.ObjValue(v.NewObject())
		rt.sess.SetGlobal("globalThis", gt)
	}
	gtID := gt.Obj()

	// std object: getenv, exit, out.puts/flush, err.puts/flush.
	stdID := v.NewObject()
	v.Define(stdID, v.Atoms.Intern("getenv"), rt.sess.RegisterNative("std.getenv", func(m *vm.Vm, _ vm.Value, args []vm.Value) vm.Res {
		if len(args) == 0 || args[0].Kind != vm.KindStr {
			return vm.Ok(vm.UndefValue())
		}
		val, ok := rt.env[m.Text(args[0].Str())]
		if !ok {
			return vm.Ok(vm.UndefValue())
		}
		return vm.Ok(engine.GoToVM(m, val))
	}))
	v.Define(stdID, v.Atoms.Intern("exit"), rt.sess.RegisterNative("std.exit", func(m *vm.Vm, _ vm.Value, args []vm.Value) vm.Res {
		code := 0
		if len(args) > 0 && args[0].Kind == vm.KindNum {
			code = int(args[0].Num)
		}
		rt.exitOnce.Do(func() {
			rt.exitCode = code
			rt.exited = true
			close(rt.exitCh)
		})
		return vm.Ok(vm.UndefValue())
	}))

	// Build std.out and std.err stream helpers.
	makeStreamObj := func(w io.Writer) vm.Value {
		id := v.NewObject()
		v.Define(id, v.Atoms.Intern("puts"), rt.sess.RegisterNative("puts", func(m *vm.Vm, _ vm.Value, args []vm.Value) vm.Res {
			if len(args) > 0 {
				s, err := m.ToString(args[0])
				if err != nil {
					return vm.ErrRes(m.ErrorValue(err))
				}
				_, _ = io.WriteString(w, s)
			}
			return vm.Ok(vm.UndefValue())
		}))
		v.Define(id, v.Atoms.Intern("flush"), rt.sess.RegisterNative("flush", func(_ *vm.Vm, _ vm.Value, _ []vm.Value) vm.Res {
			return vm.Ok(vm.UndefValue())
		}))
		return vm.ObjValue(id)
	}
	v.Define(stdID, v.Atoms.Intern("out"), makeStreamObj(rt.stdout))
	v.Define(stdID, v.Atoms.Intern("err"), makeStreamObj(rt.stderr))

	// os object: scoped open (/dev/out, /dev/urandom only), read, write, close,
	// setReadHandler, setTimeout, clearTimeout, setInterval, clearInterval.
	osID := v.NewObject()
	v.Define(osID, v.Atoms.Intern("O_RDONLY"), vm.NumValue(0))
	v.Define(osID, v.Atoms.Intern("O_WRONLY"), vm.NumValue(1))
	v.Define(osID, v.Atoms.Intern("O_CREAT"), vm.NumValue(64))
	v.Define(osID, v.Atoms.Intern("O_APPEND"), vm.NumValue(1024))

	// Register scoped virtual device open/close/read/write/setReadHandler natives.
	v.Define(osID, v.Atoms.Intern("open"), rt.sess.RegisterNative("os.open", func(m *vm.Vm, _ vm.Value, args []vm.Value) vm.Res {
		if len(args) == 0 || args[0].Kind != vm.KindStr {
			return vm.Ok(vm.NumValue(-2))
		}
		switch m.Text(args[0].Str()) {
		case "/dev/out":
			return vm.Ok(vm.NumValue(fdDevOut))
		case "/dev/urandom":
			return vm.Ok(vm.NumValue(fdUrandom))
		default:
			// All other paths are denied by sandbox policy (-ENOENT).
			return vm.Ok(vm.NumValue(-2))
		}
	}))
	v.Define(osID, v.Atoms.Intern("close"), rt.sess.RegisterNative("os.close", func(_ *vm.Vm, _ vm.Value, _ []vm.Value) vm.Res {
		return vm.Ok(vm.NumValue(0))
	}))
	v.Define(osID, v.Atoms.Intern("read"), rt.sess.RegisterNative("os.read", func(m *vm.Vm, _ vm.Value, args []vm.Value) vm.Res {
		// Validate descriptor and destination ArrayBuffer slice.
		if len(args) < 4 || args[0].Kind != vm.KindNum || args[1].Kind != vm.KindObj {
			return vm.Ok(vm.NumValue(-22))
		}
		fd, off, length := int(args[0].Num), int(args[2].Num), int(args[3].Num)
		bufSlice := arrayBufferSlice(m, args[1].Obj())
		if bufSlice == nil || off < 0 || length < 0 || off+length > len(bufSlice) {
			return vm.Ok(vm.NumValue(-22))
		}

		// Serve stdin bytes or cryptographically random bytes.
		switch fd {
		case fdStdin:
			if len(rt.stdinPending) == 0 {
				return vm.Ok(vm.NumValue(0))
			}
			n := copy(bufSlice[off:off+length], rt.stdinPending)
			rt.stdinPending = rt.stdinPending[n:]
			return vm.Ok(vm.NumValue(float64(n)))
		case fdUrandom:
			n, err := rand.Read(bufSlice[off : off+length])
			if err != nil {
				return vm.Ok(vm.NumValue(-5))
			}
			return vm.Ok(vm.NumValue(float64(n)))
		default:
			return vm.Ok(vm.NumValue(-9))
		}
	}))
	v.Define(osID, v.Atoms.Intern("write"), rt.sess.RegisterNative("os.write", func(m *vm.Vm, _ vm.Value, args []vm.Value) vm.Res {
		// Validate descriptor and source ArrayBuffer slice.
		if len(args) < 4 || args[0].Kind != vm.KindNum || args[1].Kind != vm.KindObj {
			return vm.Ok(vm.NumValue(-22))
		}
		fd, off, length := int(args[0].Num), int(args[2].Num), int(args[3].Num)
		bufSlice := arrayBufferSlice(m, args[1].Obj())
		if bufSlice == nil || off < 0 || length < 0 || off+length > len(bufSlice) {
			return vm.Ok(vm.NumValue(-22))
		}

		// Write outgoing yamux bytes to /dev/out only.
		if fd != fdDevOut {
			return vm.Ok(vm.NumValue(-9))
		}
		n, err := rt.outWrite.Write(bufSlice[off : off+length])
		if err != nil {
			return vm.Ok(vm.NumValue(-32))
		}
		return vm.Ok(vm.NumValue(float64(n)))
	}))
	v.Define(osID, v.Atoms.Intern("setReadHandler"), rt.sess.RegisterNative("os.setReadHandler", func(_ *vm.Vm, _ vm.Value, args []vm.Value) vm.Res {
		if len(args) >= 2 && args[0].Kind == vm.KindNum && int(args[0].Num) == fdStdin {
			if args[1].Kind == vm.KindNull || args[1].Kind == vm.KindUndef {
				rt.stdinHandler = vm.UndefValue()
			} else {
				rt.stdinHandler = args[1]
			}
		}
		return vm.Ok(vm.UndefValue())
	}))

	// Register Go-backed timer and interval natives.
	scheduleTimer := func(interval bool) vm.Value {
		return rt.sess.RegisterNative("os.setTimer", func(_ *vm.Vm, _ vm.Value, args []vm.Value) vm.Res {
			// Compute timer duration from optional millisecond argument.
			if len(args) < 1 {
				return vm.Ok(vm.NumValue(0))
			}
			delayMs := 0.0
			if len(args) >= 2 && args[1].Kind == vm.KindNum && args[1].Num > 0 {
				delayMs = args[1].Num
			}
			dur := time.Duration(delayMs * float64(time.Millisecond))
			if interval && dur <= 0 {
				dur = time.Millisecond
			}

			// Allocate timer ID and prepare timer entry.
			rt.timerMu.Lock()
			rt.nextTimerID++
			id := rt.nextTimerID
			te := &timerEntry{id: id, fn: args[0]}
			if interval {
				te.interval = dur
			}

			// Arm a Go timer delivering id to timerFireCh and record it in rt.timers.
			te.timer = time.AfterFunc(dur, func() {
				select {
				case rt.timerFireCh <- id:
				case <-rt.doneCh:
				}
			})
			rt.timers[id] = te
			rt.timerMu.Unlock()
			return vm.Ok(vm.NumValue(float64(id)))
		})
	}
	clearTimer := rt.sess.RegisterNative("os.clearTimer", func(_ *vm.Vm, _ vm.Value, args []vm.Value) vm.Res {
		// Stop and delete the timer entry if still active.
		if len(args) < 1 || args[0].Kind != vm.KindNum {
			return vm.Ok(vm.UndefValue())
		}
		id := int64(args[0].Num)
		rt.timerMu.Lock()
		if te, ok := rt.timers[id]; ok {
			te.canceled = true
			if te.timer != nil {
				te.timer.Stop()
			}
			delete(rt.timers, id)
		}
		rt.timerMu.Unlock()
		return vm.Ok(vm.UndefValue())
	})
	v.Define(osID, v.Atoms.Intern("setTimeout"), scheduleTimer(false))
	v.Define(osID, v.Atoms.Intern("clearTimeout"), clearTimer)
	v.Define(osID, v.Atoms.Intern("setInterval"), scheduleTimer(true))
	v.Define(osID, v.Atoms.Intern("clearInterval"), clearTimer)

	// Publish std and os on both global scope and globalThis.
	v.Define(gtID, v.Atoms.Intern("std"), vm.ObjValue(stdID))
	v.Define(gtID, v.Atoms.Intern("os"), vm.ObjValue(osID))
	rt.sess.SetGlobal("std", vm.ObjValue(stdID))
	rt.sess.SetGlobal("os", vm.ObjValue(osID))

	// Provide performance.now() for createQuickjsPerformance.
	startTime := time.Now()
	perfID := v.NewObject()
	v.Define(perfID, v.Atoms.Intern("now"), rt.sess.RegisterNative("performance.now", func(_ *vm.Vm, _ vm.Value, _ []vm.Value) vm.Res {
		return vm.Ok(vm.NumValue(float64(time.Since(startTime).Microseconds()) / 1000.0))
	}))
	v.Define(gtID, v.Atoms.Intern("performance"), vm.ObjValue(perfID))
	rt.sess.SetGlobal("performance", vm.ObjValue(perfID))

	// Provide navigator.userAgent matching QuickJSGlobalScope.
	navID := v.NewObject()
	v.Define(navID, v.Atoms.Intern("userAgent"), engine.GoToVM(v, "isojs"))
	v.Define(gtID, v.Atoms.Intern("navigator"), vm.ObjValue(navID))
	rt.sess.SetGlobal("navigator", vm.ObjValue(navID))

	// Ensure globalThis.console is visible to the boot harness.
	if c := rt.sess.VM().GetGlobal("console"); c.Kind != vm.KindUndef {
		v.Define(gtID, v.Atoms.Intern("console"), c)
	}
}

func arrayBufferSlice(m *vm.Vm, objID vm.Id) []byte {
	// Resolve the BytesView backing an ArrayBuffer or typed array.
	obj := m.Heap.Get(objID)
	if obj == nil {
		return nil
	}
	bv := obj.Bytes()
	if bv == nil || bv.Store == vm.NoID {
		return nil
	}

	// Return the underlying storage slice starting at bv.Start.
	storeObj := m.Heap.Get(bv.Store)
	if storeObj == nil {
		return nil
	}
	raw := storeObj.Storage()
	if bv.Start < 0 || bv.Start > len(raw) {
		return nil
	}
	return raw[bv.Start:]
}

func (rt *pluginRuntime) runEventLoop(ctx context.Context) error {
	// Initialize event loop state and microtask drain helper.
	v := rt.sess.VM()
	stdinOpen := true

	// Build microtask drain helper shared across loop turns.
	drainJobs := func() error {
		// Drain pending microtasks inside HostSafe so GC may collect.
		var runErr error
		v.HostSafe(func() {
			runErr = v.RunJobs()
		})
		if runErr != nil {
			if f := v.Fatal; f != nil {
				return errors.New(f.Message)
			}
			return runErr
		}
		return nil
	}

	// Drain any jobs queued during boot.
	if err := drainJobs(); err != nil {
		return err
	}

	// Loop until plugin exit, context cancel, stdin EOF with no timers, or error.
	for {
		// Exit immediately if std.exit was called.
		if rt.exited {
			if rt.exitCode != 0 {
				return errors.Errorf("plugin exited with code %d", rt.exitCode)
			}
			return nil
		}

		// Deliver any already-buffered stdin bytes before blocking.
		if len(rt.stdinPending) > 0 && rt.stdinHandler.Kind != vm.KindUndef {
			var callErr error
			v.HostSafe(func() {
				res := v.Call(rt.stdinHandler, vm.UndefValue(), nil)
				if res.IsErr {
					if f := v.Fatal; f != nil {
						callErr = errors.New(f.Message)
					} else {
						callErr = errors.New("stdin read handler threw an exception")
					}
					return
				}
				callErr = v.RunJobs()
			})
			if callErr != nil {
				return callErr
			}
			continue
		}

		var stdinCh chan []byte
		if stdinOpen {
			stdinCh = rt.stdinCh
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-rt.exitCh:
			if rt.exitCode != 0 {
				return errors.Errorf("plugin exited with code %d", rt.exitCode)
			}
			return nil
		case chunk, ok := <-stdinCh:
			if !ok {
				stdinOpen = false
				rt.timerMu.Lock()
				hasTimers := len(rt.timers) > 0
				rt.timerMu.Unlock()
				if !hasTimers {
					return nil
				}
				continue
			}
			rt.stdinPending = append(rt.stdinPending, chunk...)
		case id := <-rt.timerFireCh:
			rt.timerMu.Lock()
			te, ok := rt.timers[id]
			var fn vm.Value
			if ok && !te.canceled {
				fn = te.fn
				if te.interval > 0 {
					te.timer.Reset(te.interval)
				} else {
					delete(rt.timers, id)
				}
			}
			rt.timerMu.Unlock()
			if fn.Kind == vm.KindUndef {
				continue
			}
			var callErr error
			v.HostSafe(func() {
				res := v.Call(fn, vm.UndefValue(), nil)
				if res.IsErr {
					if f := v.Fatal; f != nil {
						callErr = errors.New(f.Message)
					} else {
						callErr = errors.New("timer callback threw an exception")
					}
					return
				}
				callErr = v.RunJobs()
			})
			if callErr != nil {
				return callErr
			}
		}
	}
}

// lastLineWriter records the last non-empty line written through it.
type lastLineWriter struct {
	mu   sync.Mutex
	w    io.Writer
	line string
}

// Write records the last non-empty line of p and forwards p to w.
func (l *lastLineWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	for _, seg := range bytes.Split(p, []byte{'\n'}) {
		if s := strings.TrimSpace(string(seg)); s != "" {
			l.line = s
		}
	}
	l.mu.Unlock()
	return l.w.Write(p)
}

// lastLine returns the last non-empty line written.
func (l *lastLineWriter) lastLine() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.line
}

var _ plugin_host.PluginHost = (*IsoJsHost)(nil)
