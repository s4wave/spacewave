package provider_spacewave_handoff

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/net/httpclient"
)

const (
	httpTimeout             = 5 * time.Second
	maxHandoffResponseBytes = 2 << 20
)

// readBoundedBody reads at most maxHandoffResponseBytes from r, failing if the
// response exceeds the bound.
func readBoundedBody(r io.Reader) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxHandoffResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxHandoffResponseBytes {
		return nil, errors.New("auth handoff response exceeds maximum size")
	}
	return body, nil
}

func buildDeleteSessionURL(apiEndpoint string) string {
	return strings.TrimRight(apiEndpoint, "/") + "/api/auth/session/delete"
}

func buildSSOSignInExchangeURL(apiEndpoint string) string {
	return strings.TrimRight(apiEndpoint, "/") + "/api/auth/sso/result/exchange"
}

func buildSSOLinkExchangeURL(apiEndpoint string) string {
	return strings.TrimRight(apiEndpoint, "/") + "/api/auth/sso/link/result/exchange"
}

func deleteAuthSession(
	ctx context.Context,
	httpCli *http.Client,
	apiEndpoint string,
	nonce string,
	wsTicket string,
) error {
	// Marshal the delete request body.
	reqBody, err := (&api.AuthSessionDeleteRequest{
		Nonce:    nonce,
		WsTicket: wsTicket,
	}).MarshalVT()
	if err != nil {
		return errors.Wrap(err, "marshal auth session delete request")
	}

	// Build the delete request.
	httpReq, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		buildDeleteSessionURL(apiEndpoint),
		bytes.NewReader(reqBody),
	)
	if err != nil {
		return errors.Wrap(err, "build auth session delete request")
	}

	// Send the delete request and read the response.
	httpReq.Header.Set("Content-Type", "application/octet-stream")
	httpResp, err := httpCli.Do(httpReq)
	if err != nil {
		return errors.Wrap(err, "delete auth session")
	}
	defer httpclient.DrainAndCloseResponseBody(httpResp)
	respBody, err := readBoundedBody(httpResp.Body)
	if err != nil {
		return errors.Wrap(err, "read auth session delete response")
	}
	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		return errors.Errorf(
			"delete auth session failed: %d: %s",
			httpResp.StatusCode,
			string(respBody),
		)
	}
	return nil
}

func cleanupAuthSession(
	httpCli *http.Client,
	apiEndpoint string,
	nonce string,
	wsTicket string,
) {
	delCtx, cancel := context.WithTimeout(context.Background(), httpTimeout)
	defer cancel()
	// Auth-session cleanup is best-effort. This package has no logger.
	deleteAuthSession(delCtx, httpCli, apiEndpoint, nonce, wsTicket)
}

// exchangeAuthSessionSignInResult exchanges a sign-in flow auth-session nonce
// for the stored OAuth result via POST /api/auth/sso/result/exchange.
// Returns nil if the cloud reports 404 (no result stored yet). The desktop
// SSO-link flow uses exchangeAuthSessionLinkResult against a different endpoint.
func exchangeAuthSessionSignInResult(
	ctx context.Context,
	httpCli *http.Client,
	apiEndpoint string,
	nonce string,
) (*api.SSOCodeExchangeResponse, error) {
	// Exchange the sign-in nonce for the result body.
	body, err := exchangeAuthSessionResultBody(
		ctx,
		httpCli,
		buildSSOSignInExchangeURL(apiEndpoint),
		nonce,
	)
	if err != nil || body == nil {
		return nil, err
	}

	// Unmarshal the result.
	var result api.SSOCodeExchangeResponse
	if err := result.UnmarshalVT(body); err != nil {
		return nil, errors.Wrap(err, "parse sso sign-in exchange response")
	}
	return &result, nil
}

// exchangeAuthSessionLinkResult exchanges a desktop SSO-link flow
// auth-session nonce for the stored relay result via POST
// /api/auth/sso/link/result/exchange. Returns nil if 404.
func exchangeAuthSessionLinkResult(
	ctx context.Context,
	httpCli *http.Client,
	apiEndpoint string,
	nonce string,
) (*api.DesktopSSOLinkResult, error) {
	// Exchange the link nonce for the result body.
	body, err := exchangeAuthSessionResultBody(
		ctx,
		httpCli,
		buildSSOLinkExchangeURL(apiEndpoint),
		nonce,
	)
	if err != nil || body == nil {
		return nil, err
	}

	// Unmarshal the result.
	var result api.DesktopSSOLinkResult
	if err := result.UnmarshalVT(body); err != nil {
		return nil, errors.Wrap(err, "parse sso link exchange response")
	}
	return &result, nil
}

func exchangeAuthSessionResultBody(
	ctx context.Context,
	httpCli *http.Client,
	exchangeURL string,
	nonce string,
) ([]byte, error) {
	// Marshal the exchange request body.
	reqBody, err := (&api.AuthSessionResultExchangeRequest{Nonce: nonce}).MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal auth session exchange request")
	}

	// Build the exchange request.
	httpReq, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		exchangeURL,
		bytes.NewReader(reqBody),
	)
	if err != nil {
		return nil, errors.Wrap(err, "build auth session exchange request")
	}

	// Send the exchange request and read the response.
	httpReq.Header.Set("Content-Type", "application/octet-stream")
	httpReq.Header.Set("Accept", "application/octet-stream")
	httpResp, err := httpCli.Do(httpReq)
	if err != nil {
		return nil, errors.Wrap(err, "exchange auth session result")
	}
	defer httpclient.DrainAndCloseResponseBody(httpResp)
	respBody, err := readBoundedBody(httpResp.Body)
	if err != nil {
		return nil, errors.Wrap(err, "read auth session exchange response")
	}

	// Treat a missing result as no result, and report any other failure.
	if httpResp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		return nil, errors.Errorf(
			"exchange auth session result failed: %d: %s",
			httpResp.StatusCode,
			string(respBody),
		)
	}
	return respBody, nil
}
