//go:build linux

package boot

import (
	"encoding/binary"
	"net"
	"testing"
	"time"
)

// serveSNTP answers one request on a loopback socket with edit applied to a
// valid reply and returns the server's address.
func serveSNTP(t *testing.T, now time.Time, edit func(resp []byte)) string {
	// Listen on loopback until the test ends.
	t.Helper()
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	// Echo the request's transmit timestamp in a stratum 1 server reply.
	go func() {
		req := make([]byte, 48)
		_, addr, err := conn.ReadFrom(req)
		if err != nil {
			return
		}
		resp := make([]byte, 48)
		resp[0], resp[1] = 0x24, 1
		copy(resp[24:32], req[40:48])
		binary.BigEndian.PutUint32(resp[40:44], uint32(now.Unix()+ntpEpochOffset)) //nolint:gosec // the NTP era wraps.
		edit(resp)
		_, _ = conn.WriteTo(resp, addr)
	}()
	return conn.LocalAddr().String()
}

// TestQuerySNTPServerReadsBothEras verifies the clock before and after the NTP
// second counter wraps in 2036.
func TestQuerySNTPServerReadsBothEras(t *testing.T) {
	for _, want := range []time.Time{
		time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2040, 1, 1, 0, 0, 0, 0, time.UTC),
	} {
		got, err := querySNTPServer(serveSNTP(t, want, func([]byte) {}))
		if err != nil || !got.Equal(want) {
			t.Errorf("got %v, %v, want %v", got, err, want)
		}
	}
}

// TestQuerySNTPServerRefusesUnusableReplies verifies that only a synchronized
// server's answer to this request can set the clock.
func TestQuerySNTPServerRefusesUnusableReplies(t *testing.T) {
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for name, edit := range map[string]func(resp []byte){
		"kiss of death":   func(resp []byte) { resp[1] = 0 },
		"unsynchronized":  func(resp []byte) { resp[0] |= 0xc0 },
		"client mode":     func(resp []byte) { resp[0] = 0x23 },
		"another request": func(resp []byte) { resp[24] ^= 1 },
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := querySNTPServer(serveSNTP(t, now, edit)); err == nil {
				t.Fatalf("accepted %v", got)
			}
		})
	}
}
