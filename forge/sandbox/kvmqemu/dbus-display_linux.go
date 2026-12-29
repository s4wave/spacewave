//go:build linux

package sandbox_kvmqemu

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"
	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/media/display/vaapiwire"
	display_virtual "github.com/s4wave/spacewave/media/display/virtual"
	"github.com/s4wave/spacewave/media/frametrack"
	"golang.org/x/sys/unix"
)

const (
	qemuDBusDest                = "org.qemu"
	qemuConsoleObjectPath       = dbus.ObjectPath("/org/qemu/Display1/Console_0")
	qemuListenerObjectPath      = dbus.ObjectPath("/org/qemu/Display1/Listener")
	qemuAudioObjectPath         = dbus.ObjectPath("/org/qemu/Display1/Audio")
	qemuAudioListenerObjectPath = dbus.ObjectPath("/org/qemu/Display1/AudioOutListener")
	qemuIfaceConsole            = "org.qemu.Display1.Console"
	qemuIfaceMouse              = "org.qemu.Display1.Mouse"
	qemuIfaceKeyboard           = "org.qemu.Display1.Keyboard"
	qemuIfaceListener           = "org.qemu.Display1.Listener"
	qemuIfaceDMABUF2            = "org.qemu.Display1.Listener.Unix.ScanoutDMABUF2"
	qemuIfaceAudio              = "org.qemu.Display1.Audio"
	qemuIfaceAudioOutListener   = "org.qemu.Display1.AudioOutListener"

	// QEMU Display1.Mouse wheel InputButton indices (QAPI InputButton).
	qemuButtonWheelUp    uint32 = 3
	qemuButtonWheelDown  uint32 = 4
	qemuButtonWheelLeft  uint32 = 7
	qemuButtonWheelRight uint32 = 8

	// defaultDBusDisplayWidth / Height / FPS match virtio-gpu-gl-pci EDID 1440p@75Hz.
	defaultDBusDisplayWidth  = 2560
	defaultDBusDisplayHeight = 1440
	defaultDBusDisplayFPS    = 75
	// minEncodeInterval caps DMA-BUF encode rate to 90.9 Hz so genuine 75 Hz
	// (13.33 ms) and 60 Hz (16.67 ms) DRM pageflips encode with 0 ms wait and
	// zero phase-beat hitching while still preventing 150 Hz double-encodes.
	minEncodeInterval = 11 * time.Millisecond
	// scanoutUpdateDedupUs suppresses only the immediate paired UpdateDMABUF
	// fired by QEMU right after ScanoutDMABUF (< 4 ms) for the same DRM flip,
	// without dropping subsequent 75 Hz (13.33 ms) in-place UpdateDMABUF frames.
	scanoutUpdateDedupUs = 4000
)

// startPrivateDBusDaemon spawns a per-sandbox private dbus-daemon listening
// strictly on socketPath (mode 0600 inside runtimeDir) with zero TCP ports.
func startPrivateDBusDaemon(runtimeDir, socketPath string) (*ownedChild, error) {
	// Write a minimal private session bus config scoped strictly to socketPath.
	_ = os.Remove(socketPath)
	confPath := filepath.Join(runtimeDir, "dbus.conf")
	conf := fmt.Sprintf(`<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-Bus Bus Configuration 1.0//EN" "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig>
  <type>session</type>
  <listen>unix:path=%s</listen>
  <auth>EXTERNAL</auth>
  <policy context="default">
    <allow send_destination="*"/>
    <allow receive_sender="*"/>
    <allow own="*"/>
  </policy>
</busconfig>
`, socketPath)
	if err := os.WriteFile(confPath, []byte(conf), 0o600); err != nil {
		return nil, errors.Wrap(err, "kvm-qemu: write private dbus.conf")
	}

	// Launch dbus-daemon as a child that cannot outlive this daemon.
	child, err := startOwnedChild(exec.Command("dbus-daemon", "--config-file="+confPath, "--nofork")) //nolint:gosec // confPath is inside private runtimeDir
	if err != nil {
		return nil, errors.Wrap(err, "kvm-qemu: start private dbus-daemon")
	}

	// Wait briefly at sandbox boot until external dbus-daemon creates socketPath.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(socketPath); err == nil {
			_ = os.Chmod(socketPath, 0o600)
			return child, nil
		}
		//gostyle:timer external
		time.Sleep(10 * time.Millisecond)
	}
	child.kill()
	return nil, errors.Errorf("kvm-qemu: private dbus socket %s did not appear", socketPath)
}

// dbusDisplayBridge connects QEMU's private D-Bus display directly to the host
// VA-API hardware encoder, VirtualDisplaySource, CursorHub, and Mouse/Keyboard.
type dbusDisplayBridge struct {
	ctx          context.Context
	cancel       context.CancelFunc
	busConn      *dbus.Conn
	p2pConn      *dbus.Conn
	audioP2PConn *dbus.Conn
	consoleObj   dbus.BusObject
	encoder      *ownedChild
	encCtrlFD    int
	encStdout    io.ReadCloser
	session      *display_virtual.Session
	source       *display_virtual.VirtualDisplaySource

	// dirtyCh coalesces UpdateDMABUF ticks to at most 1 queued encode trigger.
	dirtyCh chan struct{}
	// ctrlMtx serializes SCM_RIGHTS SetDMABUF and Encode writes to encCtrlFD.
	ctrlMtx sync.Mutex
	// scrollMtx guards fractional trackpad scroll accumulators.
	scrollMtx    sync.Mutex
	scrollAccumX float64
	scrollAccumY float64
	// hasDMABUF reports whether at least one ScanoutDMABUF has been installed.
	hasDMABUF atomic.Bool
	// lastWidth / lastHeight detect real geometry changes vs DRM pageflips.
	lastWidth  atomic.Uint32
	lastHeight atomic.Uint32
	// pendingIDR forces the next encoded frame to be an IDR keyframe.
	pendingIDR atomic.Bool
	// targetKbps stores the latest FramePacer target bitrate in kbps.
	targetKbps atomic.Uint32
	// targetFPS stores the latest FramePacer target frame rate in Hz.
	targetFPS atomic.Uint32
	// lastScanoutUs records the latest ScanoutDMABUF timestamp for UpdateDMABUF dedup.
	lastScanoutUs atomic.Int64
	// lastUpdateUs records the latest Scanout/UpdateDMABUF capture timestamp.
	lastUpdateUs atomic.Int64
	// closeOnce ensures Close is idempotent.
	closeOnce sync.Once
	// wg waits for encode trigger and frame reader goroutines on Close.
	wg sync.WaitGroup
}

// openDBusDisplayAttachment attaches directly to QEMU's private D-Bus display,
// starts spacewave-vaapi-encoder, and returns an AttachSession backed by host
// VA-API hardware H.264 encoding and direct D-Bus Mouse/Keyboard dispatch.
func openDBusDisplayAttachment(
	ctx context.Context,
	dbusSocket string,
	renderNode string,
	encoderPath string,
) (*forge_sandbox.AttachSession, error) {
	// Connect to the sandbox's private dbus-daemon and wait for QEMU Console_0.
	busConn, err := dialPrivateQemuBus(ctx, dbusSocket)
	if err != nil {
		return nil, err
	}
	consoleObj := busConn.Object(qemuDBusDest, qemuConsoleObjectPath)
	if err := waitQemuConsoleReady(ctx, consoleObj); err != nil {
		_ = busConn.Close()
		return nil, err
	}

	// Start the standalone VA-API encoder subprocess with an inherited seqpacket
	// control socket for zero-copy SCM_RIGHTS DMA-BUF fd passing.
	encoder, parentCtrlFD, encStdout, err := startVAAPIEncoder(encoderPath, renderNode)
	if err != nil {
		_ = busConn.Close()
		return nil, err
	}

	// Construct the VirtualDisplaySession wired to direct D-Bus input dispatch.
	bridgeCtx, cancel := context.WithCancel(context.Background())
	bridge := &dbusDisplayBridge{
		ctx:        bridgeCtx,
		cancel:     cancel,
		busConn:    busConn,
		consoleObj: consoleObj,
		encoder:    encoder,
		encCtrlFD:  parentCtrlFD,
		encStdout:  encStdout,
		dirtyCh:    make(chan struct{}, 1),
	}
	bridge.targetKbps.Store(12000)
	bridge.targetFPS.Store(defaultDBusDisplayFPS)
	bridge.pendingIDR.Store(true)

	// Wire VirtualDisplaySession with direct D-Bus input, keyframe, and bitrate callbacks.
	session := display_virtual.NewSession(
		bridgeCtx,
		display_virtual.CompositorConfig{
			Kind:            display_virtual.CompositorWlrootsHeadless,
			Width:           defaultDBusDisplayWidth,
			Height:          defaultDBusDisplayHeight,
			RefreshHz:       defaultDBusDisplayFPS,
			GPUCardReserved: true,
		},
		display_virtual.SelectEncoder(true, frametrack.Codec_CODEC_H264_AVC, true),
		bridge,
		bridge.requestKeyframe,
	)
	bridge.session = session
	bridge.source = session.Source()
	bridge.source.Pacer().SetTargetCallback(func(bitrateKbps, fps uint32) {
		if bitrateKbps < 1000 {
			bitrateKbps = 1000
		}
		bridge.targetKbps.Store(bitrateKbps)
		if fps >= 15 {
			bridge.targetFPS.Store(fps)
		}
	})

	// Register our p2p D-Bus listener with QEMU Console_0 before starting loops.
	p2pConn, err := bridge.registerListener(ctx)
	if err != nil {
		_ = bridge.Close()
		return nil, err
	}
	bridge.p2pConn = p2pConn

	// Optionally register a p2p D-Bus audio listener when QEMU exposes Display1.Audio.
	if audioConn, err := bridge.registerAudioListener(ctx); err == nil && audioConn != nil {
		bridge.audioP2PConn = audioConn
	}

	// Ask QEMU to advertise a 2560x1440 monitor EDID to the guest DRM driver.
	_ = consoleObj.CallWithContext(ctx, qemuIfaceConsole+".SetUIInfo", dbus.FlagNoReplyExpected,
		uint16(0), uint16(0), int32(0), int32(0), uint32(defaultDBusDisplayWidth), uint32(defaultDBusDisplayHeight))

	// Start the encoder trigger and AVCC frame reader loops.
	bridge.wg.Add(2)
	go bridge.encodeLoop()
	go bridge.readFramesLoop()

	return &forge_sandbox.AttachSession{
		Kind:                forge_sandbox.AttachmentKind_ATTACHMENT_KIND_DISPLAY,
		DisplaySession:      session,
		DisplaySource:       bridge.source,
		NewDisplayInput:     session.NewInput,
		ReleaseDisplayInput: func() error { return session.RevokeLease(context.Canceled) },
		CloseAttachment:     bridge.Close,
	}, nil
}

// dialPrivateQemuBus connects to the sandbox's private Unix dbus-daemon.
func dialPrivateQemuBus(ctx context.Context, socketPath string) (*dbus.Conn, error) {
	// Dial, authenticate, and register a bus name on the private Unix socket.
	conn, err := dbus.Dial("unix:path=" + socketPath)
	if err != nil {
		return nil, errors.Wrapf(err, "kvm-qemu: dial private dbus %s", socketPath)
	}
	if err := conn.Auth(nil); err != nil {
		_ = conn.Close()
		return nil, errors.Wrap(err, "kvm-qemu: auth private dbus")
	}
	if err := conn.Hello(); err != nil {
		_ = conn.Close()
		return nil, errors.Wrap(err, "kvm-qemu: hello private dbus")
	}
	if err := ctx.Err(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// waitQemuConsoleReady waits until QEMU publishes /org/qemu/Display1/Console_0.
func waitQemuConsoleReady(ctx context.Context, obj dbus.BusObject) error {
	// Ping external QEMU Display1.Console_0 until it registers on the bus.
	deadline := time.Now().Add(5 * time.Second)
	for {
		call := obj.CallWithContext(ctx, "org.freedesktop.DBus.Peer.Ping", 0)
		if call.Err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.Wrap(call.Err, "kvm-qemu: QEMU Display1.Console_0 did not become ready")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		//gostyle:timer external
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// startVAAPIEncoder creates a Unix SEQPACKET control socketpair and starts
// spacewave-vaapi-encoder with the child end inherited at fd 3.
func startVAAPIEncoder(encoderPath, renderNode string) (*ownedChild, int, io.ReadCloser, error) {
	// Allocate a seqpacket socketpair so SCM_RIGHTS fds arrive atomically.
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, -1, nil, errors.Wrap(err, "kvm-qemu: vaapi encoder socketpair")
	}
	parentFD := fds[0]
	childFile := os.NewFile(uintptr(fds[1]), "vaapi-ctrl")

	// Start spacewave-vaapi-encoder with childFile inherited as fd 3.
	cmd := exec.Command(encoderPath, "--render-node", renderNode) //nolint:gosec // encoderPath validated by host detection
	cmd.ExtraFiles = []*os.File{childFile}
	cmd.Stderr = os.Stderr

	// Read its output from a pipe this process owns, because the child is reaped
	// while the reader may still be draining it.
	stdout, childStdout, err := os.Pipe()
	if err != nil {
		_ = unix.Close(parentFD)
		_ = childFile.Close()
		return nil, -1, nil, errors.Wrap(err, "kvm-qemu: vaapi encoder stdout pipe")
	}
	cmd.Stdout = childStdout
	child, err := startOwnedChild(cmd)
	_ = childStdout.Close()
	if err != nil {
		_ = stdout.Close()
		_ = unix.Close(parentFD)
		_ = childFile.Close()
		return nil, -1, nil, errors.Wrap(err, "kvm-qemu: start spacewave-vaapi-encoder")
	}
	_ = childFile.Close()
	return child, parentFD, stdout, nil
}

// registerListener opens a socketpair, registers the server fd with QEMU's
// org.qemu.Display1.Console.RegisterListener, and concurrently authenticates
// the client p2p D-Bus connection exporting org.qemu.Display1.Listener.
func (b *dbusDisplayBridge) registerListener(ctx context.Context) (*dbus.Conn, error) {
	// Create a STREAM socketpair for QEMU's peer-to-peer Listener D-Bus channel.
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, errors.Wrap(err, "kvm-qemu: dbus listener socketpair")
	}
	clientFile := os.NewFile(uintptr(fds[0]), "qemu-listener-client")
	serverFD := fds[1]

	// Wrap clientFile as a *net.UnixConn so dbus.DialUnix enables Unix FD
	// passing (NEGOTIATE_UNIX_FD) for zero-copy ScanoutDMABUF2 descriptors.
	// Wrap clientFile as a *net.UnixConn so dbus.DialUnix runs p2p D-Bus over it.
	netConn, err := net.FileConn(clientFile)
	_ = clientFile.Close()
	if err != nil {
		_ = unix.Close(serverFD)
		return nil, errors.Wrap(err, "kvm-qemu: wrap listener socketpair")
	}
	unixConn, ok := netConn.(*net.UnixConn)
	if !ok {
		_ = netConn.Close()
		_ = unix.Close(serverFD)
		return nil, errors.New("kvm-qemu: listener socketpair is not *net.UnixConn")
	}

	// Start RegisterListener asynchronously because QEMU runs its blocking
	// p2p SASL AUTHENTICATION_SERVER handshake inside the RegisterListener call.
	regDone := make(chan error, 1)
	go func() {
		call := b.consoleObj.CallWithContext(ctx, qemuIfaceConsole+".RegisterListener", 0, dbus.UnixFD(serverFD)) //nolint:gosec // OS file descriptor fits int32
		_ = unix.Close(serverFD)
		regDone <- call.Err
	}()

	// Create the p2p Unix D-Bus connection and export Listener + ScanoutDMABUF2.
	p2pConn, err := dbus.DialUnix(unixConn)
	if err != nil {
		_ = unixConn.Close()
		<-regDone
		return nil, errors.Wrap(err, "kvm-qemu: create p2p dbus listener conn")
	}
	listener := &qemuDisplayListener{bridge: b}
	if err := p2pConn.Export(listener, qemuListenerObjectPath, qemuIfaceListener); err != nil {
		_ = p2pConn.Close()
		<-regDone
		return nil, err
	}
	if err := p2pConn.Export(listener, qemuListenerObjectPath, qemuIfaceDMABUF2); err != nil {
		_ = p2pConn.Close()
		<-regDone
		return nil, err
	}

	// Export Listener.Interfaces as empty so QEMU sends single-fd ScanoutDMABUF(h)
	// rather than ScanoutDMABUF2(ah), avoiding godbus/dbus/v5's ah array decode panic
	// (reflect.Set: dbus.UnixFD not assignable to dbus.UnixFDIndex).
	if _, err := prop.Export(p2pConn, qemuListenerObjectPath, map[string]map[string]*prop.Prop{
		qemuIfaceListener: {
			"Interfaces": {
				Value:    []string{},
				Writable: false,
				Emit:     prop.EmitFalse,
			},
		},
	}); err != nil {
		_ = p2pConn.Close()
		<-regDone
		return nil, err
	}
	if err := p2pConn.Export(introspect.NewIntrospectable(&introspect.Node{
		Name: string(qemuListenerObjectPath),
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{Name: qemuIfaceListener},
			{Name: qemuIfaceDMABUF2},
		},
	}), qemuListenerObjectPath, "org.freedesktop.DBus.Introspectable"); err != nil {
		_ = p2pConn.Close()
		<-regDone
		return nil, err
	}

	// Complete SASL auth with Unix FD passing and wait for RegisterListener.
	if err := p2pConn.Auth(nil); err != nil {
		_ = p2pConn.Close()
		<-regDone
		return nil, errors.Wrap(err, "kvm-qemu: p2p dbus listener auth")
	}
	if err := <-regDone; err != nil {
		_ = p2pConn.Close()
		return nil, errors.Wrap(err, "kvm-qemu: RegisterListener failed")
	}
	return p2pConn, nil
}

// registerAudioListener attaches to QEMU's optional org.qemu.Display1.Audio
// endpoint via RegisterOutListener so live VM PCM audio flows into AudioHub.
func (b *dbusDisplayBridge) registerAudioListener(ctx context.Context) (*dbus.Conn, error) {
	// Skip silently when QEMU was launched without -audiodev dbus.
	audioObj := b.busConn.Object(qemuDBusDest, qemuAudioObjectPath)
	if call := audioObj.CallWithContext(ctx, "org.freedesktop.DBus.Peer.Ping", 0); call.Err != nil {
		return nil, nil
	}

	// Create a STREAM socketpair for QEMU's peer-to-peer AudioOutListener channel.
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, errors.Wrap(err, "kvm-qemu: dbus audio listener socketpair")
	}
	clientFile := os.NewFile(uintptr(fds[0]), "qemu-audio-client")
	serverFD := fds[1]

	// Wrap clientFile as a *net.UnixConn so dbus.DialUnix runs p2p D-Bus over it.
	netConn, err := net.FileConn(clientFile)
	_ = clientFile.Close()
	if err != nil {
		_ = unix.Close(serverFD)
		return nil, errors.Wrap(err, "kvm-qemu: wrap audio socketpair")
	}
	unixConn, ok := netConn.(*net.UnixConn)
	if !ok {
		_ = netConn.Close()
		_ = unix.Close(serverFD)
		return nil, errors.New("kvm-qemu: audio socketpair is not *net.UnixConn")
	}

	// Call RegisterOutListener asynchronously while completing p2p SASL auth.
	regDone := make(chan error, 1)
	go func() {
		call := audioObj.CallWithContext(ctx, qemuIfaceAudio+".RegisterOutListener", 0, dbus.UnixFD(serverFD)) //nolint:gosec // OS file descriptor fits int32
		_ = unix.Close(serverFD)
		regDone <- call.Err
	}()

	// Export AudioOutListener and complete p2p SASL auth before waiting for registration.
	audioConn, err := dbus.DialUnix(unixConn)
	if err != nil {
		_ = unixConn.Close()
		<-regDone
		return nil, errors.Wrap(err, "kvm-qemu: create p2p dbus audio conn")
	}
	audioListener := &qemuAudioOutListener{
		bridge:  b,
		streams: make(map[uint64]audioStreamFormat),
	}
	if err := audioConn.Export(audioListener, qemuAudioListenerObjectPath, qemuIfaceAudioOutListener); err != nil {
		_ = audioConn.Close()
		<-regDone
		return nil, err
	}
	if err := audioConn.Export(introspect.NewIntrospectable(&introspect.Node{
		Name: string(qemuAudioListenerObjectPath),
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			{Name: qemuIfaceAudioOutListener},
		},
	}), qemuAudioListenerObjectPath, "org.freedesktop.DBus.Introspectable"); err != nil {
		_ = audioConn.Close()
		<-regDone
		return nil, err
	}
	if err := audioConn.Auth(nil); err != nil {
		_ = audioConn.Close()
		<-regDone
		return nil, errors.Wrap(err, "kvm-qemu: p2p dbus audio auth")
	}
	if err := <-regDone; err != nil {
		_ = audioConn.Close()
		return nil, errors.Wrap(err, "kvm-qemu: RegisterOutListener failed")
	}
	return audioConn, nil
}

// requestKeyframe asks the encoder loop to emit an IDR immediately.
func (b *dbusDisplayBridge) requestKeyframe() {
	b.pendingIDR.Store(true)
	b.signalDirty()
}

// signalDirty coalesces scanout damage ticks without blocking D-Bus callbacks.
func (b *dbusDisplayBridge) signalDirty() {
	select {
	case b.dirtyCh <- struct{}{}:
	default:
	}
}

// encodeLoop reacts immediately to DMA-BUF damage or keyframe requests while
// honoring FramePacer's targetFPS and suppressing Scanout+Update double-encodes.
func (b *dbusDisplayBridge) encodeLoop() {
	// Initialize pacing state and a reusable timer to avoid per-frame allocations.
	defer b.wg.Done()
	var lastEncode time.Time
	paceTimer := time.NewTimer(time.Hour) //gostyle:timer pacing
	if !paceTimer.Stop() {
		select {
		case <-paceTimer.C:
		default:
		}
	}
	defer paceTimer.Stop()

	// Wait for scanout damage or keyframe triggers and encode each update.
	for {
		select {
		case <-b.ctx.Done():
			return
		case <-b.dirtyCh:
		}
		if !b.hasDMABUF.Load() {
			continue
		}

		// Compute the pacing floor from FramePacer targetFPS (8 ms ceiling at 60 Hz
		// so 16.67 ms flips fire in 0 ms; longer only when congested below 60 Hz).
		interval := minEncodeInterval
		if fps := b.targetFPS.Load(); fps > 0 && fps < defaultDBusDisplayFPS {
			if target := time.Second/time.Duration(fps) - 2*time.Millisecond; target > interval {
				interval = target
			}
		}
		if !lastEncode.IsZero() {
			if wait := interval - time.Since(lastEncode); wait > 0 && !b.pendingIDR.Load() {
				paceTimer.Reset(wait)
				select {
				case <-b.ctx.Done():
					return
				case <-paceTimer.C:
				}
			}
		}

		// Send one fixed 16-byte EncodeMsg to spacewave-vaapi-encoder.
		capturedUs := b.lastUpdateUs.Load()
		if capturedUs == 0 {
			capturedUs = time.Now().UnixMicro()
		}
		msg := vaapiwire.EncodeMsg{
			ForceIDR:     b.pendingIDR.Swap(false),
			BitrateKbps:  b.targetKbps.Load(),
			CapturedAtUs: capturedUs,
		}
		raw := msg.Marshal()
		b.ctrlMtx.Lock()
		err := unix.Sendmsg(b.encCtrlFD, raw[:], nil, nil, 0)
		b.ctrlMtx.Unlock()
		lastEncode = time.Now()
		if err != nil {
			return
		}
	}
}

// readFramesLoop reads encoded AVCC frames from spacewave-vaapi-encoder stdout
// and hands ownership straight to VirtualDisplaySource with zero extra copies.
func (b *dbusDisplayBridge) readFramesLoop() {
	defer b.wg.Done()
	reader := bufio.NewReaderSize(b.encStdout, 256*1024)
	var cachedFormat *frametrack.PictureFormat
	for {
		frame, err := vaapiwire.ReadEncodedFrame(reader)
		if err != nil {
			return
		}
		avccChanged := len(frame.AVCCDesc) > 0 &&
			(cachedFormat == nil || !bytes.Equal(cachedFormat.GetDecoderDescription(), frame.AVCCDesc))
		if cachedFormat == nil || avccChanged ||
			cachedFormat.GetWidth() != frame.Width || cachedFormat.GetHeight() != frame.Height {
			desc := frame.AVCCDesc
			if len(desc) == 0 && cachedFormat != nil {
				desc = cachedFormat.GetDecoderDescription()
			}
			cachedFormat = &frametrack.PictureFormat{
				Codec:              frametrack.Codec_CODEC_H264_AVC,
				Width:              frame.Width,
				Height:             frame.Height,
				DecoderDescription: desc,
			}
		}
		capturedAt := time.Now()
		if frame.CapturedAtUs > 0 {
			capturedAt = time.UnixMicro(frame.CapturedAtUs)
		}
		b.source.PushOwnedEncodedFrameTimed(
			cachedFormat,
			frame.Payload,
			frame.Keyframe,
			capturedAt,
			frame.CapturedAtUs,
			frame.EncodedAtUs,
		)
	}
}

// installDMABUF forwards QEMU's DMA-BUF fds to spacewave-vaapi-encoder over
// SCM_RIGHTS and triggers an immediate IDR encode on initial scanout or resize.
func (b *dbusDisplayBridge) installDMABUF(msg vaapiwire.SetDMABUFMsg, fds []int) error {
	// Send SetDMABUF metadata and DMA-BUF file descriptors atomically.
	raw := msg.Marshal()
	oob := unix.UnixRights(fds...)
	b.ctrlMtx.Lock()
	err := unix.Sendmsg(b.encCtrlFD, raw[:], oob, nil, 0)
	b.ctrlMtx.Unlock()
	if err != nil {
		return err
	}

	// Evaluate all three atomic swaps eagerly so initial setup updates width and
	// height on frame 1 instead of triggering 3 back-to-back startup IDRs.
	hadDMABUF := b.hasDMABUF.Swap(true)
	prevW := b.lastWidth.Swap(msg.Width)
	prevH := b.lastHeight.Swap(msg.Height)
	if !hadDMABUF || prevW != msg.Width || prevH != msg.Height {
		b.pendingIDR.Store(true)
	}

	// Signal dirtyCh on every DRM pageflip so 60 Hz KWin flips encode immediately.
	nowUs := time.Now().UnixMicro()
	b.lastScanoutUs.Store(nowUs)
	b.lastUpdateUs.Store(nowUs)
	b.signalDirty()
	return nil
}

// MovePointer dispatches absolute pointer coordinates straight to QEMU
// org.qemu.Display1.Mouse.SetAbsPosition without waiting for a reply.
func (b *dbusDisplayBridge) MovePointer(_ context.Context, x, y float64) error {
	// Clamp coordinates to non-negative integers and send one-way over D-Bus.
	if x < 0 {
		x = 0
	}
	if y < 0 {
		y = 0
	}
	return b.consoleObj.Call(qemuIfaceMouse+".SetAbsPosition", dbus.FlagNoReplyExpected, uint32(x), uint32(y)).Err
}

// SetPointerButton dispatches mouse button transitions directly to QEMU
// org.qemu.Display1.Mouse.Press or Release without waiting for a reply.
func (b *dbusDisplayBridge) SetPointerButton(_ context.Context, evdevButton int32, pressed bool) error {
	// Translate Linux BTN_* to QEMU InputButton and dispatch one-way.
	qbtn, ok := evdevButtonToQemu(evdevButton)
	if !ok {
		return nil
	}
	method := qemuIfaceMouse + ".Release"
	if pressed {
		method = qemuIfaceMouse + ".Press"
	}
	return b.consoleObj.Call(method, dbus.FlagNoReplyExpected, qbtn).Err
}

// SetKey dispatches keyboard key transitions directly to QEMU
// org.qemu.Display1.Keyboard.Press or Release without waiting for a reply.
func (b *dbusDisplayBridge) SetKey(_ context.Context, evdevKeycode int32, pressed bool) error {
	// Translate Linux evdev code to QEMU QNum and dispatch one-way.
	qnum := evdevToQNum(evdevKeycode)
	if qnum == 0 {
		return nil
	}
	method := qemuIfaceKeyboard + ".Release"
	if pressed {
		method = qemuIfaceKeyboard + ".Press"
	}
	return b.consoleObj.Call(method, dbus.FlagNoReplyExpected, qnum).Err
}

// Scroll accumulates fractional mouse wheel and trackpad CSS pixel deltas and
// injects discrete wheel clicks via org.qemu.Display1.Mouse Press/Release.
func (b *dbusDisplayBridge) Scroll(_ context.Context, deltaX, deltaY float64) error {
	// Compute discrete vertical and horizontal clicks under scrollMtx.
	b.scrollMtx.Lock()
	ticksY := accumulateScrollTicks(&b.scrollAccumY, deltaY)
	ticksX := accumulateScrollTicks(&b.scrollAccumX, deltaX)
	b.scrollMtx.Unlock()

	// Emit wheel-down/up and wheel-right/left clicks one-way over D-Bus.
	if err := b.emitWheelTicks(ticksY, qemuButtonWheelDown, qemuButtonWheelUp); err != nil {
		return err
	}
	return b.emitWheelTicks(ticksX, qemuButtonWheelRight, qemuButtonWheelLeft)
}

// emitWheelTicks sends |ticks| QEMU Mouse Press+Release wheel clicks.
func (b *dbusDisplayBridge) emitWheelTicks(ticks int, positiveBtn, negativeBtn uint32) error {
	// Resolve the button index and positive click count, then dispatch each click.
	btn := positiveBtn
	count := ticks
	if count < 0 {
		btn = negativeBtn
		count = -count
	}
	for range count {
		if err := b.consoleObj.Call(qemuIfaceMouse+".Press", dbus.FlagNoReplyExpected, btn).Err; err != nil {
			return err
		}
		if err := b.consoleObj.Call(qemuIfaceMouse+".Release", dbus.FlagNoReplyExpected, btn).Err; err != nil {
			return err
		}
	}
	return nil
}

// Close tears down the D-Bus connections, VA-API encoder subprocess, and
// VirtualDisplaySession cleanly.
func (b *dbusDisplayBridge) Close() error {
	// Stop the encoder, close D-Bus sockets, and join background workers once.
	b.closeOnce.Do(func() {
		// Signal the encoder subprocess to stop and close its control socket.
		b.cancel()
		if b.encCtrlFD >= 0 {
			var stop [1]byte
			stop[0] = vaapiwire.OpStop
			b.ctrlMtx.Lock()
			_ = unix.Sendmsg(b.encCtrlFD, stop[:], nil, nil, 0)
			_ = unix.Close(b.encCtrlFD)
			b.encCtrlFD = -1
			b.ctrlMtx.Unlock()
		}

		// Close stdout, D-Bus connections, and the virtual display session.
		if b.encStdout != nil {
			_ = b.encStdout.Close()
		}
		if b.audioP2PConn != nil {
			_ = b.audioP2PConn.Close()
		}
		if b.p2pConn != nil {
			_ = b.p2pConn.Close()
		}
		if b.busConn != nil {
			_ = b.busConn.Close()
		}
		if b.session != nil {
			_ = b.session.Close()
		}

		// Wait for worker goroutines and reap the VA-API encoder child process.
		b.wg.Wait()
		b.encoder.kill()
	})
	return nil
}

// qemuDisplayListener implements QEMU's org.qemu.Display1.Listener and
// org.qemu.Display1.Listener.Unix.ScanoutDMABUF2 D-Bus callback interfaces.
type qemuDisplayListener struct {
	bridge *dbusDisplayBridge
}

// ScanoutDMABUF2 receives multi-plane DRM DMA-BUF scanout descriptors from QEMU.
func (l *qemuDisplayListener) ScanoutDMABUF2(
	dmabuf []dbus.UnixFD,
	_, _, width, height uint32,
	offset, stride []uint32,
	numPlanes, fourcc, backingWidth, backingHeight uint32,
	modifier uint64,
	y0Top bool,
) *dbus.Error {
	// Always close the received DMA-BUF fds once forwarded to the encoder.
	fds := make([]int, len(dmabuf))
	for i, fd := range dmabuf {
		fds[i] = int(fd)
	}
	defer func() {
		for _, fd := range fds {
			if fd >= 0 {
				_ = unix.Close(fd)
			}
		}
	}()
	if len(fds) == 0 || numPlanes == 0 || numPlanes > 4 {
		return nil
	}

	// Forward DMA-BUF geometry and fds over SCM_RIGHTS to spacewave-vaapi-encoder.
	msg := vaapiwire.SetDMABUFMsg{
		NumPlanes:     uint8(numPlanes),
		Y0Top:         y0Top,
		Width:         width,
		Height:        height,
		FourCC:        fourcc,
		BackingWidth:  backingWidth,
		BackingHeight: backingHeight,
		Modifier:      modifier,
	}
	for i := 0; i < int(numPlanes) && i < 4; i++ {
		if i < len(offset) {
			msg.Offsets[i] = offset[i]
		}
		if i < len(stride) {
			msg.Strides[i] = stride[i]
		}
	}
	if err := l.bridge.installDMABUF(msg, fds[:min(len(fds), int(numPlanes))]); err != nil {
		return dbus.MakeFailedError(err)
	}
	return nil
}

// ScanoutDMABUF receives single-plane DRM DMA-BUF scanout descriptors from QEMU.
func (l *qemuDisplayListener) ScanoutDMABUF(
	dmabuf dbus.UnixFD,
	width, height, stride, fourcc uint32,
	modifier uint64,
	y0Top bool,
) *dbus.Error {
	return l.ScanoutDMABUF2(
		[]dbus.UnixFD{dmabuf},
		0, 0, width, height,
		[]uint32{0}, []uint32{stride},
		1, fourcc, width, height,
		modifier, y0Top,
	)
}

// UpdateDMABUF notifies the bridge that the guest committed a damaged region
// to the active DMA-BUF scanout, skipping duplicate commits immediately
// following a ScanoutDMABUF pageflip.
func (l *qemuDisplayListener) UpdateDMABUF(_, _, _, _ int32) *dbus.Error {
	// Skip redundant UpdateDMABUF ticks paired with a ScanoutDMABUF flip.
	nowUs := time.Now().UnixMicro()
	if nowUs-l.bridge.lastScanoutUs.Load() < scanoutUpdateDedupUs {
		return nil
	}
	l.bridge.lastUpdateUs.Store(nowUs)
	l.bridge.signalDirty()
	return nil
}

// Scanout handles software fallback scanouts (ignored when DMA-BUF is active).
func (l *qemuDisplayListener) Scanout(_, _, _, _ uint32, _ []byte) *dbus.Error {
	return nil
}

// Update handles software fallback dirty rectangles.
func (l *qemuDisplayListener) Update(_, _, _, _ int32, _, _ uint32, _ []byte) *dbus.Error {
	return nil
}

// Disable notifies that the guest temporarily disabled display output.
func (l *qemuDisplayListener) Disable() *dbus.Error {
	return nil
}

// MouseSet notifies guest cursor position changes (ignored; client owns cursor).
func (l *qemuDisplayListener) MouseSet(_, _, _ int32) *dbus.Error {
	return nil
}

// CursorDefine converts QEMU's BGRA8888 hardware cursor bitmap into RGBA8888
// and publishes it to the deduplicated CursorHub for zero-lag native cursors.
func (l *qemuDisplayListener) CursorDefine(width, height, hotX, hotY int32, data []byte) *dbus.Error {
	// Publish a hidden cursor when QEMU clears the hardware cursor shape.
	if width <= 0 || height <= 0 {
		l.bridge.session.PublishCursor(&frametrack.CursorImage{Hidden: true})
		return nil
	}
	need := int(width) * int(height) * 4
	if len(data) < need {
		return nil
	}

	// Convert pixman little-endian ARGB32 (BGRA bytes) to RGBA8888.
	rgba := make([]byte, need)
	for i := 0; i < need; i += 4 {
		rgba[i] = data[i+2]
		rgba[i+1] = data[i+1]
		rgba[i+2] = data[i]
		rgba[i+3] = data[i+3]
	}
	l.bridge.session.PublishCursor(&frametrack.CursorImage{
		Width:    uint32(width),
		Height:   uint32(height),
		HotspotX: uint32(max(int32(0), hotX)),
		HotspotY: uint32(max(int32(0), hotY)),
		Rgba:     rgba,
	})
	return nil
}

// qemuAudioOutListener implements QEMU's org.qemu.Display1.AudioOutListener
// D-Bus callback interface, forwarding active PCM output into AudioHub.
type qemuAudioOutListener struct {
	bridge  *dbusDisplayBridge
	mtx     sync.Mutex
	streams map[uint64]audioStreamFormat
}

// Init registers a guest playback stream's PCM format with QEMU.
func (a *qemuAudioOutListener) Init(
	id uint64,
	bits uint8,
	isSigned bool,
	isFloat bool,
	freq uint32,
	nchannels uint8,
	_, _ uint32,
	be bool,
) *dbus.Error {
	a.mtx.Lock()
	a.streams[id] = audioStreamFormat{
		freq:     freq,
		channels: nchannels,
		bits:     bits,
		isSigned: isSigned,
		isFloat:  isFloat,
		be:       be,
		enabled:  true,
	}
	a.mtx.Unlock()
	return nil
}

// Fini removes a closed guest audio output stream.
func (a *qemuAudioOutListener) Fini(id uint64) *dbus.Error {
	a.mtx.Lock()
	delete(a.streams, id)
	a.mtx.Unlock()
	return nil
}

// SetEnabled toggles active playback state for one guest audio stream.
func (a *qemuAudioOutListener) SetEnabled(id uint64, enabled bool) *dbus.Error {
	a.mtx.Lock()
	if st, ok := a.streams[id]; ok {
		st.enabled = enabled
		a.streams[id] = st
	}
	a.mtx.Unlock()
	return nil
}

// SetVolume updates the guest mute flag for one audio output stream.
func (a *qemuAudioOutListener) SetVolume(id uint64, mute bool, _ []byte) *dbus.Error {
	a.mtx.Lock()
	if st, ok := a.streams[id]; ok {
		st.muted = mute
		a.streams[id] = st
	}
	a.mtx.Unlock()
	return nil
}

// Write normalizes incoming guest PCM audio to s16le, suppresses sustained
// digital silence, splits into control-sized chunks, and publishes to AudioHub.
func (a *qemuAudioOutListener) Write(id uint64, data []byte) *dbus.Error {
	// Snapshot the stream format and normalize incoming PCM to s16le.
	a.mtx.Lock()
	st, ok := a.streams[id]
	if !ok || !st.enabled || st.muted || len(data) == 0 {
		a.mtx.Unlock()
		return nil
	}
	pcm := normalizePCMToS16LE(st, data)
	if len(pcm) == 0 {
		a.mtx.Unlock()
		return nil
	}

	// Skip sustained digital silence while keeping one trailing silent chunk.
	if isPCMAllZero(pcm) {
		if !st.wasSound {
			a.mtx.Unlock()
			return nil
		}
		st.wasSound = false
	} else {
		st.wasSound = true
	}
	a.streams[id] = st
	a.mtx.Unlock()

	// Fan out control-sized PCM chunks non-blockingly into AudioHub.
	for _, chunk := range splitAudioChunks(pcm, st.channels) {
		a.bridge.session.PublishAudio(&frametrack.AudioFrame{
			SampleRate: st.freq,
			Channels:   uint32(st.channels),
			PcmS16Le:   chunk,
		})
	}
	return nil
}

// _ is a type assertion.
var (
	_ display_virtual.InputDispatcher  = (*dbusDisplayBridge)(nil)
	_ display_virtual.ScrollDispatcher = (*dbusDisplayBridge)(nil)
)
