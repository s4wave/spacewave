// Package conformance compares Spacewave Go implementations with the compiled
// Lean 4 oracle over a persistent line-delimited stdio process.
package conformance

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
)

// OracleEnv is the environment variable naming the built Lean oracle binary.
const OracleEnv = "SPACEWAVE_LEAN_ORACLE"

// Client talks to one persistent line-delimited JSON Lean oracle subprocess.
type Client struct {
	// cmd is the running oracle process.
	cmd *exec.Cmd
	// stdin writes JSON request lines to the oracle.
	stdin io.WriteCloser
	// writer buffers lines written to stdin.
	writer *bufio.Writer
	// reader scans JSON response lines from stdout.
	reader *bufio.Reader
	// stderr captures any diagnostic output emitted by the oracle.
	stderr bytes.Buffer
	// mtx serializes request/response exchanges and shutdown.
	mtx sync.Mutex
	// closed records whether Close has already terminated the process.
	closed bool
}

// OraclePath returns the Lean oracle path, skipping when the environment
// variable is unset.
func OraclePath(t testing.TB) string {
	// Require a configured oracle binary before running conformance checks.
	t.Helper()
	oracle := os.Getenv(OracleEnv)
	if oracle == "" {
		t.Skipf("%s is not set; build it with bun run lean", OracleEnv)
	}
	return oracle
}

// Open starts one persistent Lean oracle process for the lifetime of t.
func Open(t testing.TB) *Client {
	// Resolve the oracle path and launch the subprocess.
	t.Helper()
	client, err := NewClient(OraclePath(t))
	if err != nil {
		t.Fatalf("start lean oracle: %v", err)
	}

	// Register cleanup so the subprocess exits when the test or fuzz worker ends.
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Errorf("close lean oracle: %v", err)
		}
	})
	return client
}

// NewClient launches the Lean oracle binary at oraclePath and prepares its
// line-delimited stdio pipes.
func NewClient(oraclePath string) (*Client, error) {
	// Connect stdin and stdout pipes before starting the oracle binary.
	cmd := exec.Command(oraclePath)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("open oracle stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("open oracle stdout: %w", err)
	}

	// Construct the buffered client and start the oracle process.
	client := &Client{
		cmd:    cmd,
		stdin:  stdin,
		writer: bufio.NewWriter(stdin),
		reader: bufio.NewReader(stdout),
	}
	cmd.Stderr = &client.stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("start oracle process: %w", err)
	}
	return client, nil
}

// Call sends one JSON request line to the persistent oracle and returns the
// raw JSON response line without its trailing newline.
func (c *Client) Call(request []byte) ([]byte, error) {
	// Reject embedded newlines because the stdio protocol is line-delimited.
	if bytes.IndexByte(request, '\n') >= 0 {
		return nil, errors.New("oracle request must be single-line JSON")
	}

	// Serialize the write and flush under the client mutex.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if c.closed {
		return nil, errors.New("oracle client is closed")
	}
	if _, err := c.writer.Write(request); err != nil {
		return nil, fmt.Errorf("write oracle request: %w", err)
	}
	if err := c.writer.WriteByte('\n'); err != nil {
		return nil, fmt.Errorf("write oracle newline: %w", err)
	}
	if err := c.writer.Flush(); err != nil {
		return nil, fmt.Errorf("flush oracle request: %w", err)
	}

	// Read the matching single-line JSON response from stdout.
	line, err := c.reader.ReadBytes('\n')
	if err != nil {
		if detail := strings.TrimSpace(c.stderr.String()); detail != "" {
			return nil, fmt.Errorf("read oracle response (%s): %w", detail, err)
		}
		return nil, fmt.Errorf("read oracle response: %w", err)
	}
	return bytes.TrimRight(line, "\r\n"), nil
}

// Close closes the oracle's stdin pipe and waits for the process to exit.
func (c *Client) Close() error {
	// Mark closed once and signal EOF on stdin to stop the serve loop.
	c.mtx.Lock()
	if c.closed {
		c.mtx.Unlock()
		return nil
	}
	c.closed = true
	stdinErr := c.stdin.Close()
	c.mtx.Unlock()

	// Wait for clean process exit and surface any stderr diagnostics.
	waitErr := c.cmd.Wait()
	if waitErr != nil {
		if detail := strings.TrimSpace(c.stderr.String()); detail != "" {
			return fmt.Errorf("wait oracle process (%s): %w", detail, waitErr)
		}
		return fmt.Errorf("wait oracle process: %w", waitErr)
	}
	return stdinErr
}
