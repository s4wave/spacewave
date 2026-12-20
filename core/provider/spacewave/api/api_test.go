package provider_spacewave_api

import "testing"

func TestCloudOfferUint32RejectsOverflow(t *testing.T) {
	// Assert the recover guard fires when cloudOfferUint32 overflows uint32.
	defer func() {
		if recover() == nil {
			t.Fatal("cloudOfferUint32 accepted a value above uint32 range")
		}
	}()
	cloudOfferUint32(uint64(^uint32(0))+1, "test")
}
