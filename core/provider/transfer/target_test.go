package provider_transfer

import "testing"

// TestSameSource checks that sameSource matches provider, account, and storage
// volume IDs, and treats legacy origins without a volume ID as distinct from
// origins that carry one.
func TestSameSource(t *testing.T) {
	// Define cases covering same volume, different volume, legacy empty volume,
	// and mismatched provider or account.
	cases := []struct {
		name string
		a    *TransferOrigin
		b    *TransferOrigin
		want bool
	}{
		{
			name: "same provider account and volume",
			a: &TransferOrigin{
				SourceProviderId: "local",
				SourceAccountId:  "acct-1",
				SourceVolumeId:   "vol-a",
			},
			b: &TransferOrigin{
				SourceProviderId: "local",
				SourceAccountId:  "acct-1",
				SourceVolumeId:   "vol-a",
			},
			want: true,
		},
		{
			name: "same provider and account but different volume",
			a: &TransferOrigin{
				SourceProviderId: "local",
				SourceAccountId:  "acct-1",
				SourceVolumeId:   "vol-a",
			},
			b: &TransferOrigin{
				SourceProviderId: "local",
				SourceAccountId:  "acct-1",
				SourceVolumeId:   "vol-b",
			},
			want: false,
		},
		{
			name: "legacy stored origin without volume does not match new source",
			a: &TransferOrigin{
				SourceProviderId: "local",
				SourceAccountId:  "acct-1",
			},
			b: &TransferOrigin{
				SourceProviderId: "local",
				SourceAccountId:  "acct-1",
				SourceVolumeId:   "vol-a",
			},
			want: false,
		},
		{
			name: "new stored origin does not match legacy source without volume",
			a: &TransferOrigin{
				SourceProviderId: "local",
				SourceAccountId:  "acct-1",
				SourceVolumeId:   "vol-a",
			},
			b: &TransferOrigin{
				SourceProviderId: "local",
				SourceAccountId:  "acct-1",
			},
			want: false,
		},
		{
			name: "both origins without volume match",
			a: &TransferOrigin{
				SourceProviderId: "local",
				SourceAccountId:  "acct-1",
			},
			b: &TransferOrigin{
				SourceProviderId: "local",
				SourceAccountId:  "acct-1",
			},
			want: true,
		},
		{
			name: "different account with same volume",
			a: &TransferOrigin{
				SourceProviderId: "local",
				SourceAccountId:  "acct-1",
				SourceVolumeId:   "vol-a",
			},
			b: &TransferOrigin{
				SourceProviderId: "local",
				SourceAccountId:  "acct-2",
				SourceVolumeId:   "vol-a",
			},
			want: false,
		},
		{
			name: "different provider with same account and volume",
			a: &TransferOrigin{
				SourceProviderId: "local",
				SourceAccountId:  "acct-1",
				SourceVolumeId:   "vol-a",
			},
			b: &TransferOrigin{
				SourceProviderId: "spacewave",
				SourceAccountId:  "acct-1",
				SourceVolumeId:   "vol-a",
			},
			want: false,
		},
	}

	// Verify each pair against the expected sameSource verdict.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sameSource(tc.a, tc.b); got != tc.want {
				t.Fatalf("sameSource(%v, %v) = %v; want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}
