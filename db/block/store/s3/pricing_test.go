package block_store_s3

import (
	"math"
	"testing"
)

// TestPricingForEndpoint maps endpoints to the price lists of their services.
func TestPricingForEndpoint(t *testing.T) {
	cases := []struct {
		endpoint string
		want     *Pricing
	}{
		{"s3.us-east-1.amazonaws.com", awsPricing},
		{"https://acct.r2.cloudflarestorage.com", r2Pricing},
		{"s3.us-west-004.backblazeb2.com", b2Pricing},
		{"s3.wasabisys.com", wasabiPricing},
		{"127.0.0.1:9000", selfHostedPricing},
		{"http://192.168.1.10:9000", selfHostedPricing},
		{"minio:9000", selfHostedPricing},
		{"localhost:9000", selfHostedPricing},
		{"storage.example.com", awsPricing},
		{"8.8.8.8", awsPricing},
	}
	for _, c := range cases {
		if got := PricingForEndpoint(c.endpoint); got != c.want {
			t.Errorf("PricingForEndpoint(%q) = %+v, want %+v", c.endpoint, got, c.want)
		}
	}
}

// TestPricingValidate accepts free and priced lists and rejects negative or
// unbounded prices.
func TestPricingValidate(t *testing.T) {
	cases := []struct {
		name    string
		pricing *Pricing
		valid   bool
	}{
		{"unset", nil, true},
		{"free same-region egress", &Pricing{StorageGbMonth: 0.023, ClassAPerMillion: 5, ClassBPerMillion: 0.4}, true},
		{"negative storage", &Pricing{StorageGbMonth: -1}, false},
		{"infinite egress", &Pricing{EgressGb: math.Inf(1)}, false},
		{"not a number", &Pricing{ClassBPerMillion: math.NaN()}, false},
	}
	for _, c := range cases {
		if err := c.pricing.Validate(); (err == nil) != c.valid {
			t.Errorf("%s: Validate = %v, want valid %v", c.name, err, c.valid)
		}
	}
}
