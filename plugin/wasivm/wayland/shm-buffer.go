package wayland

import (
	"image"
	"io"

	"github.com/pkg/errors"
)

// shmBuffer is a wl_buffer: a pixel array in a shared memory pool. Both of
// its formats store each pixel as the bytes blue, green, red and alpha or
// padding, with the colors premultiplied by the alpha.
type shmBuffer struct {
	// pool is the pool holding the pixels.
	pool *shmPool
	// id is the buffer's object id.
	id uint32
	// offset is the first pixel's offset in the pool.
	offset int64
	// width and height are the buffer's size in pixels.
	width, height int
	// stride is the distance between rows in bytes.
	stride int
	// opaque is set for the format whose fourth byte is padding.
	opaque bool
	// destroyed is set once the client destroys the buffer.
	destroyed bool
}

// request handles wl_buffer.destroy.
func (b *shmBuffer) request(op uint16, _ *message) error {
	if op == bufferDestroy {
		b.pool.c.destroy(b.id)
		b.destroy()
	}
	return nil
}

// destroy releases the buffer's hold on its pool.
func (b *shmBuffer) destroy() {
	b.destroyed = true
	b.pool.unref()
}

// shmBandSize is the most bytes of whole rows a buffer reads at once.
const shmBandSize = 32 << 10

// read returns the area r of the buffer as premultiplied RGBA pixels, opaque
// when the buffer is. A pool file shorter than its declared size reads as
// zeros past its end.
func (b *shmBuffer) read(r image.Rectangle) ([]byte, error) {
	// Size the bands of rows to read, each ending at its last row's pixels. The
	// client picks the stride, so a wide one reads a row at a time rather than
	// the gaps between the rows.
	if r.Empty() {
		return nil, nil
	}
	width := 4 * r.Dx()
	rows := min(max(shmBandSize/b.stride, 1), r.Dy())
	band := make([]byte, (rows-1)*b.stride+width)
	pix := make([]byte, width*r.Dy())

	// Read each band and reorder its pixels' bytes, replacing padding with
	// opaque alpha.
	for top := 0; top < r.Dy(); top += rows {
		count := min(rows, r.Dy()-top)
		part := band[:(count-1)*b.stride+width]
		start := b.offset + int64(r.Min.Y+top)*int64(b.stride) + int64(4*r.Min.X)
		n, err := b.pool.file.ReadAt(part, start)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		clear(part[n:])
		for y := range count {
			row := part[y*b.stride:]
			out := pix[(top+y)*width:]
			for x := range r.Dx() {
				alpha := row[4*x+3]
				if b.opaque {
					alpha = 0xff
				}
				out[4*x], out[4*x+1], out[4*x+2], out[4*x+3] = row[4*x+2], row[4*x+1], row[4*x], alpha
			}
		}
	}
	return pix, nil
}

// _ is a type assertion.
var _ object = (*shmBuffer)(nil)
