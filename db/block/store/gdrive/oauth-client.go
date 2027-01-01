package block_store_gdrive

// OAuthClient identifies a user's Google Cloud OAuth client of the
// "TVs and Limited Input devices" type.
type OAuthClient struct {
	// ClientID is the Google Cloud OAuth client ID.
	ClientID string
	// ClientSecret is the Google Cloud OAuth client secret.
	ClientSecret string
}
