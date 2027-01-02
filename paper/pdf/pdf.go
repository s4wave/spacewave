// Package paper_pdf writes scanned pages as a PDF.
//
// Write stores each JPEG unchanged, one per page at its true size, so a
// document loses no quality. Read returns the pages of a document that Write
// made, so a caller can add pages to it later.
package paper_pdf

import (
	"bytes"
	"io"
	"math"
	"strconv"

	"github.com/pkg/errors"
	paper_scanner "github.com/s4wave/spacewave/paper/scanner"
)

// header starts every document Write makes. Its comment marks the fixed layout
// that Read relies on, and its high bytes mark the file as binary.
const header = "%PDF-1.4\n%\xe2\xe3\xcf\xd3 spacewave-scan-1\n"

// maxPages bounds the pages of one document.
const maxPages = 10000

// ErrForeign reports a PDF that Write did not make.
var ErrForeign = errors.New("the PDF was not made by a scan, so pages cannot be added to it")

// Page is one scanned page.
type Page struct {
	// Info describes the picture.
	Info *paper_scanner.Page
	// JPEG is the picture.
	JPEG []byte
}

// Write writes the pages as one PDF.
//
// Objects 1 and 2 are the catalog and the page list. Each page takes the next
// three: the page, the picture, and the instructions that draw the picture
// across the whole page.
func Write(w io.Writer, pages []*Page) error {
	// Require at least one page, which every PDF has.
	if len(pages) == 0 || len(pages) > maxPages {
		return errors.Errorf("a document has 1 to %d pages, not %d", maxPages, len(pages))
	}

	// Write the catalog and the page list.
	d := &document{w: w}
	d.text(header)
	d.object("<</Type/Catalog/Pages 2 0 R>>")
	kids := make([]byte, 0, 10*len(pages))
	for i := range pages {
		kids = strconv.AppendInt(kids, int64(3+3*i), 10)
		kids = append(kids, " 0 R "...)
	}
	d.object("<</Type/Pages/Count " + strconv.Itoa(len(pages)) + "/Kids[" + string(kids) + "]>>")

	// Write each page with its picture.
	for i, page := range pages {
		info := page.Info
		if info.GetWidth() == 0 || info.GetHeight() == 0 || info.GetResolution() == 0 {
			return errors.Errorf("page %d has no size", i+1)
		}
		color := "/DeviceGray"
		if info.GetColorMode() == paper_scanner.ColorMode_COLOR_MODE_COLOR {
			color = "/DeviceRGB"
		}
		width, height := points(info.GetWidth(), info.GetResolution()), points(info.GetHeight(), info.GetResolution())
		picture, drawing := strconv.Itoa(4+3*i), strconv.Itoa(5+3*i)
		d.object("<</Type/Page/Parent 2 0 R/MediaBox[0 0 " + width + " " + height + "]/Resources<</XObject<</I " +
			picture + " 0 R>>>>/Contents " + drawing + " 0 R>>")
		d.stream("/Type/XObject/Subtype/Image/Width "+number(info.GetWidth())+"/Height "+number(info.GetHeight())+
			"/ColorSpace"+color+"/BitsPerComponent 8/Filter/DCTDecode/Resolution "+number(info.GetResolution()), page.JPEG)
		d.stream("", []byte("q "+width+" 0 0 "+height+" 0 0 cm /I Do Q"))
	}
	return d.finish()
}

// Read returns the pages of a document that Write made. It returns ErrForeign
// for any other PDF.
func Read(data []byte) ([]*Page, error) {
	// Require the mark of this package.
	rest, ok := bytes.CutPrefix(data, []byte(header))
	if !ok {
		return nil, ErrForeign
	}

	// Collect each picture, skipping over its bytes by their length.
	var pages []*Page
	for {
		_, picture, found := bytes.Cut(rest, []byte("<</Type/XObject/Subtype/Image"))
		if !found {
			break
		}
		attributes, body, found := bytes.Cut(picture, []byte(">>stream\n"))
		size, ok := attribute(attributes, "/Length ")
		if !found || !ok || size > uint64(len(body)) {
			return nil, errors.New("the PDF is damaged")
		}
		width, ok := attributeUint32(attributes, "/Width ")
		if !ok {
			return nil, errors.New("the PDF is damaged")
		}
		height, ok := attributeUint32(attributes, "/Height ")
		if !ok {
			return nil, errors.New("the PDF is damaged")
		}
		resolution, ok := attributeUint32(attributes, "/Resolution ")
		if !ok {
			return nil, errors.New("the PDF is damaged")
		}
		info := &paper_scanner.Page{
			Width:      width,
			Height:     height,
			Resolution: resolution,
			DataSize:   size,
		}
		if bytes.Contains(attributes, []byte("/DeviceRGB")) {
			info.ColorMode = paper_scanner.ColorMode_COLOR_MODE_COLOR
		}
		pages = append(pages, &Page{Info: info, JPEG: body[:size]})
		rest = body[size:]
	}
	if len(pages) == 0 {
		return nil, errors.New("the PDF is damaged")
	}
	return pages, nil
}

// document writes numbered objects and remembers where each starts.
type document struct {
	// w receives the document.
	w io.Writer
	// size is the number of bytes written.
	size int
	// offsets contains the start of each object, in number order from 1.
	offsets []int
	// err is the first write error, after which nothing is written.
	err error
}

// text writes a string.
func (d *document) text(s string) {
	d.write([]byte(s))
}

// write writes bytes unless an earlier write failed.
func (d *document) write(data []byte) {
	if d.err != nil {
		return
	}
	n, err := d.w.Write(data)
	d.size += n
	d.err = err
}

// object writes the next object.
func (d *document) object(body string) {
	d.offsets = append(d.offsets, d.size)
	d.text(strconv.Itoa(len(d.offsets)) + " 0 obj\n" + body + "\nendobj\n")
}

// stream writes the next object with a dictionary and data.
func (d *document) stream(attributes string, data []byte) {
	d.offsets = append(d.offsets, d.size)
	d.text(strconv.Itoa(len(d.offsets)) + " 0 obj\n<<" + attributes + "/Length " + strconv.Itoa(len(data)) + ">>stream\n")
	d.write(data)
	d.text("\nendstream\nendobj\n")
}

// finish writes the table of object positions, whose entries are 20 bytes
// each, and the trailer.
func (d *document) finish() error {
	// Point to each object, then to the table itself.
	start, count := d.size, strconv.Itoa(len(d.offsets)+1)
	d.text("xref\n0 " + count + "\n0000000000 65535 f \n")
	for _, offset := range d.offsets {
		digits := strconv.Itoa(offset)
		d.text("0000000000"[:max(10-len(digits), 0)] + digits + " 00000 n \n")
	}
	d.text("trailer\n<</Size " + count + "/Root 1 0 R>>\nstartxref\n" + strconv.Itoa(start) + "\n%%EOF\n")
	return d.err
}

// points formats a length in pixels as PDF points, 72 to the inch.
func points(pixels, resolution uint32) string {
	return strconv.FormatFloat(float64(pixels)*72/float64(resolution), 'f', -1, 64)
}

// number formats an attribute value.
func number(value uint32) string {
	return strconv.FormatUint(uint64(value), 10)
}

// attributeUint32 returns the uint32 value after name in a dictionary.
func attributeUint32(attributes []byte, name string) (uint32, bool) {
	value, ok := attribute(attributes, name)
	if !ok || value > math.MaxUint32 {
		return 0, false
	}
	return uint32(value), true
}

// attribute returns the unsigned integer after name in a dictionary.
func attribute(attributes []byte, name string) (uint64, bool) {
	// Read the digits up to the next separator.
	_, rest, found := bytes.Cut(attributes, []byte(name))
	if !found {
		return 0, false
	}
	end := bytes.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
	if end < 0 {
		end = len(rest)
	}
	value, err := strconv.ParseUint(string(rest[:end]), 10, 64)
	if err != nil {
		return 0, false
	}
	return value, true
}
