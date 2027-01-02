//go:build linux

package boot

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net"
	"time"

	"golang.org/x/sys/unix"
)

const (
	// ntpEpochOffset is seconds between 1900-01-01 (NTP epoch) and 1970-01-01 (Unix epoch).
	ntpEpochOffset = 2208988800
	// sntpPacketSize is the length of an SNTP packet without extensions.
	sntpPacketSize = 48
	// minValidYear triggers SNTP sync on boards without a battery-backed RTC (e.g. Pi 4).
	minValidYear = 2025
)

// sntpServers lists anycast IP literals first so clock sync works even before DNS,
// followed by public NTP hostnames.
var sntpServers = []string{
	"162.159.200.1:123",
	"216.239.35.0:123",
	"time.cloudflare.com:123",
}

// syncClockAsync synchronizes the system clock via SNTP in the background when
// the kernel booted without a valid hardware RTC (year < minValidYear).
func syncClockAsync() {
	// Skip when the host already has a valid wall-clock time.
	if time.Now().Year() >= minValidYear {
		return
	}

	// Retry briefly while Ethernet or Wi-Fi finishes acquiring a route.
	go func() {
		for range 30 {
			if t, err := querySNTP(); err == nil {
				tv := unix.NsecToTimeval(t.UnixNano())
				if setErr := unix.Settimeofday(&tv); setErr == nil {
					println("SPACEWAVE_OS_CLOCK_SYNCED utc=" + t.UTC().Format(time.RFC3339))
					return
				}
			}
			//gostyle:timer external
			time.Sleep(2 * time.Second)
		}
	}()
}

// querySNTP performs a single 48-byte SNTPv4 client query against sntpServers.
func querySNTP() (time.Time, error) {
	// Try each server in order with a short UDP deadline.
	var lastErr error
	for _, addr := range sntpServers {
		t, err := querySNTPServer(addr)
		if err == nil {
			return t, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("no sntp servers configured")
	}
	return time.Time{}, lastErr
}

// querySNTPServer sends one SNTPv4 packet to addr and decodes the transmit timestamp.
func querySNTPServer(addr string) (time.Time, error) {
	// Open a UDP socket with a 2-second round-trip deadline.
	conn, err := net.DialTimeout("udp4", addr, 2*time.Second)
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))

	// Send a minimal SNTPv4 client request (LI=0, VN=4, Mode=3 -> 0x23) whose
	// transmit timestamp is a nonce the server echoes.
	var req [sntpPacketSize]byte
	req[0] = 0x23
	if _, err := rand.Read(req[40:48]); err != nil {
		return time.Time{}, err
	}
	if _, err := conn.Write(req[:]); err != nil {
		return time.Time{}, err
	}

	// Read the reply and decode it against the nonce.
	var resp [sntpPacketSize]byte
	n, err := conn.Read(resp[:])
	if err != nil {
		return time.Time{}, err
	}
	return parseSNTPReply(resp[:n], req[40:48])
}

// parseSNTPReply returns the transmit time of a synchronized server's reply to
// the request that carried nonce.
func parseSNTPReply(resp, nonce []byte) (time.Time, error) {
	// Accept only a server-mode reply that echoes this request's nonce.
	if len(resp) < sntpPacketSize {
		return time.Time{}, errors.New("short sntp response")
	}
	if resp[0]&0x07 != 4 || !bytes.Equal(resp[24:32], nonce) {
		return time.Time{}, errors.New("sntp response does not answer this request")
	}

	// Refuse a server without a clock: leap indicator 3 is unsynchronized and
	// stratum 0 is a kiss-of-death packet.
	if resp[0]>>6 == 3 || resp[1] == 0 || resp[1] > 15 {
		return time.Time{}, errors.New("sntp server is not synchronized")
	}

	// Count seconds without the high bit from the era that starts in 2036.
	secs := int64(binary.BigEndian.Uint32(resp[40:44]))
	if secs < 1<<31 {
		secs += 1 << 32
	}
	t := time.Unix(secs-ntpEpochOffset, 0).UTC()
	if t.Year() < minValidYear {
		return time.Time{}, errors.New("invalid sntp timestamp")
	}
	return t, nil
}
