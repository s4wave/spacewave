package provider_spacewave

import (
	"testing"

	"github.com/sirupsen/logrus"
)

// NewTestProviderAccount creates a session-only ProviderAccount named
// test-account, reached through endpoint with a fresh session key.
func NewTestProviderAccount(t *testing.T, endpoint string) *ProviderAccount {
	t.Helper()
	priv, _ := generateTestKeypair(t)
	le := logrus.New().WithField("test", t.Name())
	acc, err := NewSessionAccount(le, endpoint, "test-account", priv)
	if err != nil {
		t.Fatal(err)
	}
	return acc
}
