package forge_lib_git_clone

import (
	"context"

	"github.com/go-git/go-git/v6/plumbing/client"
	"github.com/go-git/go-git/v6/plumbing/transport"
	transport_ssh "github.com/go-git/go-git/v6/plumbing/transport/ssh"
	"github.com/pkg/errors"
)

// ErrNoSSHKey is returned for an SSH remote when the job brings no key.
var ErrNoSSHKey = errors.New("git over ssh needs the job's own key, since a Worker does not lend its own; use an https URL for a public repository")

// hasSSHKey reports whether authMethod can sign in without the Worker's keys.
// A PublicKeys that only names a user has no Signer, and the Git client would
// panic on it.
func hasSSHKey(authMethod client.SSHAuth) bool {
	if keys, ok := authMethod.(*transport_ssh.PublicKeys); ok {
		return keys != nil && keys.Signer != nil
	}
	return authMethod != nil
}

// refusedSSH is the SSH transport of a job without a key. The Git client's own
// one would sign in with the Worker's SSH agent, to a host that the Worker
// user's ~/.ssh/config may choose.
type refusedSSH struct{}

// Handshake refuses the connection.
func (refusedSSH) Handshake(context.Context, *transport.Request) (transport.Session, error) {
	return nil, ErrNoSSHKey
}

// _ is a type assertion
var _ transport.Transport = refusedSSH{}
