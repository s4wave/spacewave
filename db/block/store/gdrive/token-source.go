package block_store_gdrive

import (
	"context"
	"sync"

	"github.com/pkg/errors"
	"golang.org/x/oauth2"
)

// TokenSource returns the access tokens of one refresh token, refreshing
// them as they expire. Once Google refuses the refresh token with
// invalid_grant, every TokenSource of it returns ErrSignInAgain without
// calling Google.
type TokenSource struct {
	// key is the refresh token's credential key.
	key string
	// fresh builds a source that refreshes and caches the access token.
	fresh func() oauth2.TokenSource

	// mtx guards src and last. It is never held across a refresh.
	mtx sync.Mutex
	// src refreshes and caches the access token.
	src oauth2.TokenSource
	// last is the access token src returned last.
	last string
}

// Key returns the credential key of the refresh token.
func (s *TokenSource) Key() string {
	return s.key
}

// Token returns a valid access token, refreshing it when it expired. It
// returns ErrSignInAgain when Google refuses the refresh token.
func (s *TokenSource) Token(ctx context.Context) (string, error) {
	// Stop at a token Google already refused.
	if _, refused := refusedTokens.Load(s.key); refused {
		return "", ErrSignInAgain
	}

	// Refresh, remembering a refusal for every source of the token.
	s.mtx.Lock()
	src := s.src
	s.mtx.Unlock()
	tok, err := src.Token()
	if err != nil {
		if IsInvalidGrant(err) {
			refusedTokens.Store(s.key, struct{}{})
			return "", ErrSignInAgain
		}
		return "", errors.Wrap(err, "refresh google drive access token")
	}

	// Remember the access token, so Unauthorized can drop it.
	s.mtx.Lock()
	if s.src == src {
		s.last = tok.AccessToken
	}
	s.mtx.Unlock()
	return tok.AccessToken, nil
}

// Unauthorized drops the cached access token after Drive refused it, as after
// the user revoked the app's access, so the next Token refreshes it and
// learns whether Google still accepts the refresh token.
func (s *TokenSource) Unauthorized(accessToken string) {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if s.last == accessToken {
		s.src, s.last = s.fresh(), ""
	}
}
