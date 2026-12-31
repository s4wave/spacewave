package paper_scanner

import (
	"io"
	"slices"

	"github.com/pkg/errors"
)

const (
	// partSize is the size of one piece of a page.
	partSize = 256 << 10
	// maxPageSize bounds the picture of one page.
	maxPageSize = 256 << 20
)

// SendPage sends a page as its description, then its picture in pieces.
func SendPage(page *Page, jpeg []byte, send func(*PagePart) error) error {
	if err := send(&PagePart{Body: &PagePart_Page{Page: page}}); err != nil {
		return err
	}
	for data := range slices.Chunk(jpeg, partSize) {
		if err := send(&PagePart{Body: &PagePart_Data{Data: data}}); err != nil {
			return err
		}
	}
	return nil
}

// ReadPages joins a page stream and calls emit with each whole page until recv
// returns io.EOF. It refuses a stream that ends inside a page.
func ReadPages(recv func() (*PagePart, error), emit func(page *Page, jpeg []byte) error) error {
	var page *Page
	var jpeg []byte
	for {
		// Read the next part. The stream may end only between pages.
		part, err := recv()
		if err == io.EOF && page == nil {
			return nil
		}
		if err == io.EOF {
			return io.ErrUnexpectedEOF
		}
		if err != nil {
			return err
		}

		// Start a page, or add to the current one.
		switch body := part.GetBody().(type) {
		case *PagePart_Page:
			if page != nil || body.Page.GetDataSize() == 0 || body.Page.GetDataSize() > maxPageSize {
				return errors.New("damaged page stream")
			}
			page, jpeg = body.Page, nil
		case *PagePart_Data:
			if page == nil || uint64(len(jpeg)+len(body.Data)) > page.GetDataSize() {
				return errors.New("damaged page stream")
			}
			jpeg = append(jpeg, body.Data...)
		}

		// Hand over the page once its last byte arrived.
		if page != nil && uint64(len(jpeg)) == page.GetDataSize() {
			if err := emit(page, jpeg); err != nil {
				return err
			}
			page, jpeg = nil, nil
		}
	}
}
