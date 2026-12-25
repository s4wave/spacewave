package dex_session

import (
	"net"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/block"
)

// countedConn counts the writes a session makes on its stream.
type countedConn struct {
	net.Conn
	// writes counts Write calls.
	writes int
}

// Write counts the call and writes through.
func (c *countedConn) Write(p []byte) (int, error) {
	c.writes++
	return c.Conn.Write(p)
}

// BenchmarkTransferBlock measures sending one block between two sessions over
// loopback TCP at the default chunk size.
func BenchmarkTransferBlock(b *testing.B) {
	for _, size := range []int{4 << 10, 768 << 10} {
		b.Run("size="+strconv.Itoa(size), func(b *testing.B) {
			// Connect the sessions over TCP, so each write is a system call.
			lis, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				b.Fatal(err)
			}
			defer lis.Close()
			out, err := net.Dial("tcp", lis.Addr().String())
			if err != nil {
				b.Fatal(err)
			}
			in, err := lis.Accept()
			if err != nil {
				b.Fatal(err)
			}
			conn := &countedConn{Conn: out}
			sender, receiver := NewDexSession(conn, 0, 0), NewDexSession(in, 0, 0)
			defer sender.Close()
			defer receiver.Close()

			// Build the block.
			data := make([]byte, size)
			ref, err := block.BuildBlockRef(data, nil)
			if err != nil {
				b.Fatal(err)
			}

			// Transfer the block once per iteration.
			b.SetBytes(int64(size))
			b.ReportAllocs()
			errCh := make(chan error, 1)
			for b.Loop() {
				go func() { errCh <- sender.SendBlock(1, ref, data) }()
				if _, _, _, err := receiver.ReceiveBlock(0); err != nil {
					b.Fatal(err)
				}
				if err := <-errCh; err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(conn.writes)/float64(b.N), "writes/op")
		})
	}
}

// _ is a type assertion.
var _ net.Conn = (*countedConn)(nil)
