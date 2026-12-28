package block_store_gdrive

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
	"golang.org/x/oauth2"
)

// DeviceFlow signs in to Google Drive with the OAuth device authorization
// grant: it shows the user a code to enter at a URL, then polls until the
// user approves or denies it or the code expires.
type DeviceFlow struct {
	// Config is the OAuth client.
	Config *oauth2.Config
	// HTTPClient sends the calls. Nil uses a client with a timeout.
	HTTPClient *http.Client
	// Wait sleeps d before a poll. Nil waits on a timer.
	Wait func(ctx context.Context, d time.Duration) error
}

// Start requests the device and user codes.
func (f *DeviceFlow) Start(ctx context.Context) (*DeviceCode, error) {
	// Request the codes with the drive.file scope.
	ctx = context.WithValue(ctx, oauth2.HTTPClient, f.httpClient())
	da, err := f.Config.DeviceAuth(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "start google drive sign-in")
	}
	if da.DeviceCode == "" || da.UserCode == "" || da.VerificationURI == "" {
		return nil, errors.New("google answered the sign-in without its codes")
	}

	// Default the poll interval as RFC 8628 requires.
	interval := time.Duration(da.Interval) * time.Second
	if interval <= 0 {
		interval = defaultPollInterval
	}
	return &DeviceCode{
		UserCode:        da.UserCode,
		VerificationURL: da.VerificationURI,
		Interval:        interval,
		Expiry:          da.Expiry,
		deviceCode:      da.DeviceCode,
	}, nil
}

// Poll waits for the user to approve the sign-in and returns its token,
// which holds the refresh token. It polls at the code's interval and adds
// slowDownStep after each slow_down answer. It returns ErrAccessDenied when
// the user denies the sign-in and ErrDeviceCodeExpired when the code expires.
func (f *DeviceFlow) Poll(ctx context.Context, code *DeviceCode) (*oauth2.Token, error) {
	interval := code.Interval
	for {
		// Wait out the interval, then exchange the device code.
		if err := f.wait(ctx, interval); err != nil {
			return nil, err
		}
		tok, errCode, err := f.exchange(ctx, code.deviceCode)

		// Return the token, or the outcome the error code names.
		switch errCode {
		case "":
			if err != nil {
				return nil, err
			}
			return tok, nil
		case "authorization_pending":
		case "slow_down":
			interval += slowDownStep
		case "access_denied":
			return nil, ErrAccessDenied
		case "expired_token":
			return nil, ErrDeviceCodeExpired
		default:
			return nil, errors.Errorf("google drive sign-in failed: %s", errCode)
		}

		// Give up once the code has expired without an answer naming it.
		if !code.Expiry.IsZero() && !time.Now().Before(code.Expiry) {
			return nil, ErrDeviceCodeExpired
		}
	}
}

// exchange sends one device code exchange. It returns the token, or the
// OAuth error code of a refusal, or an error for any other failure. Errors
// never carry the answer's body, which may hold a token.
func (f *DeviceFlow) exchange(ctx context.Context, deviceCode string) (*oauth2.Token, string, error) {
	// Post the device code with the client's credentials.
	form := url.Values{
		"client_id":     {f.Config.ClientID},
		"client_secret": {f.Config.ClientSecret},
		"device_code":   {deviceCode},
		"grant_type":    {deviceGrantType},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.Config.Endpoint.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := f.httpClient().Do(req)
	if err != nil {
		return nil, "", errors.Wrap(err, "poll google drive sign-in")
	}
	defer resp.Body.Close()

	// Parse the answer as a token or an OAuth error.
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, "", errors.Wrap(err, "read google drive sign-in answer")
	}
	var p fastjson.Parser
	v, err := p.ParseBytes(data)
	if err != nil {
		return nil, "", errors.Errorf("google answered the sign-in poll with http %d and no JSON", resp.StatusCode)
	}
	if errCode := string(v.GetStringBytes("error")); errCode != "" {
		return nil, errCode, nil
	}
	if resp.StatusCode >= 300 {
		return nil, "", errors.Errorf("google answered the sign-in poll with http %d", resp.StatusCode)
	}

	// Require the refresh token the backend keeps.
	tok := &oauth2.Token{
		AccessToken:  string(v.GetStringBytes("access_token")),
		RefreshToken: string(v.GetStringBytes("refresh_token")),
		TokenType:    string(v.GetStringBytes("token_type")),
	}
	if secs := v.GetInt64("expires_in"); secs > 0 {
		tok.Expiry = time.Now().Add(time.Duration(secs) * time.Second)
	}
	if tok.RefreshToken == "" {
		return nil, "", errors.New("google approved the sign-in without a refresh token")
	}
	return tok, "", nil
}

// httpClient returns the client of the flow's calls.
func (f *DeviceFlow) httpClient() *http.Client {
	if f.HTTPClient != nil {
		return f.HTTPClient
	}
	return oauthHTTPClient
}

// wait sleeps d before a poll, or returns when ctx ends.
func (f *DeviceFlow) wait(ctx context.Context, d time.Duration) error {
	if f.Wait != nil {
		return f.Wait(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	//gostyle:timer backoff
	case <-t.C:
		return nil
	}
}
