//go:build !goscript

package plugin_host_isojs

import (
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"

	"github.com/aperturerobotics/controllerbus/config"
)

// ConfigID is the config identifier for the IsoJS plugin host.
const ConfigID = ControllerID

// DefaultMaxHeapBytes is the default per-plugin JS heap limit (512 MiB).
const DefaultMaxHeapBytes uint64 = 512 << 20

// Config configures the pure-Go IsoJS plugin host controller.
type Config struct {
	// MaxHeapBytes caps each plugin's IsoJS heap in bytes; zero uses DefaultMaxHeapBytes.
	MaxHeapBytes uint64 `json:"maxHeapBytes,omitempty"`
}

// Reset resets the config to its zero value.
func (c *Config) Reset() { *c = Config{} }

// SizeVT returns the protobuf wire size of Config.
func (c *Config) SizeVT() int {
	if c == nil || c.MaxHeapBytes == 0 {
		return 0
	}
	var buf [binary.MaxVarintLen64]byte
	return 1 + binary.PutUvarint(buf[:], c.MaxHeapBytes)
}

// MarshalToSizedBufferVT marshals Config into a pre-sized buffer.
func (c *Config) MarshalToSizedBufferVT(dAtA []byte) (int, error) {
	// Skip encoding when MaxHeapBytes is zero.
	if c == nil || c.MaxHeapBytes == 0 {
		return 0, nil
	}

	// Encode field 1 (max_heap_bytes) as a varint at the tail of dAtA.
	i := len(dAtA)
	var buf [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(buf[:], c.MaxHeapBytes)
	i -= n
	copy(dAtA[i:], buf[:n])

	// Prepend the field 1 varint tag.
	i--
	dAtA[i] = 0x08
	return len(dAtA) - i, nil
}

// MarshalVT marshals Config to protobuf wire bytes.
func (c *Config) MarshalVT() ([]byte, error) {
	// Allocate a sized buffer and marshal into it.
	size := c.SizeVT()
	buf := make([]byte, size)
	n, err := c.MarshalToSizedBufferVT(buf)
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}

// UnmarshalVT unmarshals Config from protobuf wire bytes.
func (c *Config) UnmarshalVT(data []byte) error {
	for len(data) > 0 {
		tag, n := binary.Uvarint(data)
		if n <= 0 {
			return nil
		}
		data = data[n:]
		if tag == 0x08 {
			v, m := binary.Uvarint(data)
			if m <= 0 {
				return nil
			}
			c.MaxHeapBytes = v
			data = data[m:]
		} else {
			break
		}
	}
	return nil
}

// MarshalJSON encodes Config as JSON without reflection.
func (c *Config) MarshalJSON() ([]byte, error) {
	if c == nil || c.MaxHeapBytes == 0 {
		return []byte("{}"), nil
	}
	return fmt.Appendf(nil, `{"maxHeapBytes":%d}`, c.MaxHeapBytes), nil
}

// UnmarshalJSON decodes Config from JSON without reflection.
func (c *Config) UnmarshalJSON(data []byte) error {
	// Parse optional maxHeapBytes field if present.
	s := strings.TrimSpace(string(data))
	if _, after, ok := strings.Cut(s, `"maxHeapBytes"`); ok {
		if _, valStr, ok := strings.Cut(after, ":"); ok {
			valStr = strings.TrimSpace(strings.TrimRight(valStr, "} \t\r\n"))
			if v, err := strconv.ParseUint(valStr, 10, 64); err == nil {
				c.MaxHeapBytes = v
			}
		}
	}
	return nil
}

// NewConfig constructs a new default IsoJS host config.
func NewConfig() *Config {
	return &Config{}
}

// GetConfigID returns the unique string for this configuration type.
func (c *Config) GetConfigID() string {
	return ConfigID
}

// EqualsConfig checks if the config is equal to another.
func (c *Config) EqualsConfig(other config.Config) bool {
	oc, ok := other.(*Config)
	if !ok {
		return false
	}
	return c.MaxHeapBytes == oc.MaxHeapBytes
}

// Validate checks the configuration.
func (c *Config) Validate() error {
	return nil
}

// GetMaxHeapBytes returns the configured heap cap or DefaultMaxHeapBytes.
func (c *Config) GetMaxHeapBytes() uint64 {
	if c == nil || c.MaxHeapBytes == 0 {
		return DefaultMaxHeapBytes
	}
	return c.MaxHeapBytes
}

var _ config.Config = (*Config)(nil)
