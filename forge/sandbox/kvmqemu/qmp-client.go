package sandbox_kvmqemu

import (
	"bufio"
	"context"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
)

// QMPClient speaks the QEMU Machine Protocol (JSON-lines over a Unix domain
// socket) for graceful shutdown, status queries, and snapshot control.
type QMPClient struct {
	// conn is the underlying QMP Unix domain socket connection.
	conn net.Conn
	// reader reads newline-delimited QMP JSON messages.
	reader *bufio.Reader
	// mtx serializes request/response pairs on conn.
	mtx sync.Mutex
}

// DialQMP connects to a QEMU QMP Unix domain socket and completes the
// mandatory QMP greeting + qmp_capabilities handshake.
func DialQMP(ctx context.Context, socketPath string) (*QMPClient, error) {
	// Connect to the QMP Unix domain socket under ctx.
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return nil, errors.Wrap(err, "qmp: dial unix socket")
	}
	client := &QMPClient{
		conn:   conn,
		reader: bufio.NewReader(conn),
	}

	// Read the QMP greeting banner and negotiate capabilities.
	if err := client.handshake(ctx); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return client, nil
}

// handshake reads the initial QMP greeting banner and executes
// qmp_capabilities.
func (c *QMPClient) handshake(ctx context.Context) error {
	// Apply the context deadline and verify the QMP greeting banner line.
	c.applyDeadline(ctx)
	defer c.clearDeadline()
	line, err := c.reader.ReadBytes('\n')
	if err != nil {
		return errors.Wrap(err, "qmp: read greeting")
	}
	val, err := fastjson.ParseBytes(line)
	if err != nil {
		return errors.Wrap(err, "qmp: decode greeting")
	}
	if !val.Exists("QMP") {
		return errors.New("qmp: missing QMP greeting banner")
	}

	// Enter command mode via qmp_capabilities.
	_, err = c.executeLocked(ctx, "qmp_capabilities")
	return err
}

// Execute sends one QMP command and waits for its matching return or error
// response, skipping interleaved asynchronous QMP events.
func (c *QMPClient) Execute(ctx context.Context, cmd string) (*fastjson.Value, error) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return c.executeLocked(ctx, cmd)
}

// ExecuteWithURI sends a QMP command with a single "uri" string argument and
// waits for its matching return or error response.
func (c *QMPClient) ExecuteWithURI(ctx context.Context, cmd, uri string) (*fastjson.Value, error) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	payload := `{"execute":` + strconv.Quote(cmd) + `,"arguments":{"uri":` + strconv.Quote(uri) + "}}\n"
	return c.executePayloadLocked(ctx, cmd, payload)
}

// executeLocked sends cmd and reads until a return or error envelope arrives.
func (c *QMPClient) executeLocked(ctx context.Context, cmd string) (*fastjson.Value, error) {
	payload := `{"execute":` + strconv.Quote(cmd) + "}\n"
	return c.executePayloadLocked(ctx, cmd, payload)
}

// executePayloadLocked writes payload and reads until a return or error
// envelope arrives, skipping asynchronous QMP events.
func (c *QMPClient) executePayloadLocked(ctx context.Context, cmd, payload string) (*fastjson.Value, error) {
	// Write the newline-terminated QMP execute command under deadline.
	c.applyDeadline(ctx)
	defer c.clearDeadline()
	if _, err := c.conn.Write([]byte(payload)); err != nil {
		return nil, errors.Wrapf(err, "qmp: write %s", cmd)
	}

	// Skip asynchronous events until the command's return or error arrives.
	for {
		line, err := c.reader.ReadBytes('\n')
		if err != nil {
			return nil, errors.Wrapf(err, "qmp: read response for %s", cmd)
		}
		val, err := fastjson.ParseBytes(line)
		if err != nil {
			return nil, errors.Wrapf(err, "qmp: decode response for %s", cmd)
		}
		if len(val.GetStringBytes("event")) > 0 {
			continue
		}
		if errObj := val.Get("error"); errObj != nil {
			class := string(errObj.GetStringBytes("class"))
			desc := strings.TrimSpace(string(errObj.GetStringBytes("desc")))
			return nil, errors.Errorf("qmp: %s failed (%s): %s", cmd, class, desc)
		}
		return val.Get("return"), nil
	}
}

// Stop pauses guest vCPU execution via QMP stop.
func (c *QMPClient) Stop(ctx context.Context) error {
	_, err := c.Execute(ctx, "stop")
	return err
}

// Cont resumes guest vCPU execution via QMP cont.
func (c *QMPClient) Cont(ctx context.Context) error {
	_, err := c.Execute(ctx, "cont")
	return err
}

// Migrate triggers an outgoing QEMU live migration stream to uri.
func (c *QMPClient) Migrate(ctx context.Context, uri string) error {
	_, err := c.ExecuteWithURI(ctx, "migrate", uri)
	return err
}

// MigrateIncoming triggers an incoming QEMU live migration restore from uri.
func (c *QMPClient) MigrateIncoming(ctx context.Context, uri string) error {
	_, err := c.ExecuteWithURI(ctx, "migrate-incoming", uri)
	return err
}

// SystemPowerdown requests a graceful ACPI powerdown inside the guest.
func (c *QMPClient) SystemPowerdown(ctx context.Context) error {
	_, err := c.Execute(ctx, "system_powerdown")
	return err
}

// Quit instructs QEMU to exit cleanly.
func (c *QMPClient) Quit(ctx context.Context) error {
	_, err := c.Execute(ctx, "quit")
	return err
}

// QueryStatus returns the guest's current runstate from QEMU.
func (c *QMPClient) QueryStatus(ctx context.Context) (bool, string, error) {
	// Execute query-status and read the running and status fields.
	ret, err := c.Execute(ctx, "query-status")
	if err != nil {
		return false, "", err
	}
	if ret == nil {
		return false, "", errors.New("qmp: empty query-status return")
	}
	return ret.GetBool("running"), string(ret.GetStringBytes("status")), nil
}

// Close closes the underlying QMP Unix domain socket connection.
func (c *QMPClient) Close() error {
	if c == nil || c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

// applyDeadline sets conn's deadline from ctx, defaulting to 5 seconds when
// ctx has no explicit deadline.
func (c *QMPClient) applyDeadline(ctx context.Context) {
	if deadline, ok := ctx.Deadline(); ok {
		_ = c.conn.SetDeadline(deadline)
		return
	}
	_ = c.conn.SetDeadline(time.Now().Add(5 * time.Second))
}

// clearDeadline clears any active deadline on conn.
func (c *QMPClient) clearDeadline() {
	_ = c.conn.SetDeadline(time.Time{})
}
