package daemon

import (
	"context"

	"github.com/loaapp/workspace/engine"
)

// WithLoopbackRemote is deps for a daemon whose engine talks to the git
// server at url, plain http on loopback: a test's own server, which no
// configuration can name.
func WithLoopbackRemote(deps Deps, url string) Deps {
	deps.remote = func(r *engine.Remote) { r.URL, r.Loopback = url, true }
	return deps
}

// CheckCredentialFile is the check of the credential's file for a daemon
// running as the user me in the group mine.
func CheckCredentialFile(path string, me, mine uint32) error {
	return checkCredentialFile(path, me, mine)
}

// Tick is one tick of the daemon's engine, which Serve makes on its own
// ticker: for a test that is handed the handler and never serves.
func (d *Daemon) Tick() { _ = d.eng().Watch(d.base) }

// Attempt adds an attempt to the start's proof, for a test that shows a
// start is refused when one succeeds.
func (d *Daemon) Attempt(what, script string) {
	d.more = append(d.more, attempt{what: what, script: script})
}

// KeychainBuilt says the macOS keychain is in this build.
const KeychainBuilt = keychainBuilt

// DefaultSecretsSourceFor is the default source of a build that has the
// keychain, or has not.
func DefaultSecretsSourceFor(built bool) string { return defaultSecretsSource(built) }

// SecretsFaults is what is wrong with the choice of source in a build that
// has the keychain, or has not.
func SecretsFaults(s SecretsConfig, built bool) []string { return s.faults(built) }

// WithPlaceContext is deps whose clone has the context f makes of the daemon's.
func WithPlaceContext(deps Deps, f func(context.Context) (context.Context, context.CancelFunc)) Deps {
	deps.placeCtx = f
	return deps
}

// WithFailingToken is deps whose swap of the token is asked first: an error
// from fail fails it.
func WithFailingToken(deps Deps, fail func() error) Deps { deps.failToken = fail; return deps }

// Engine is the daemon's engine, nil before it is built.
func (d *Daemon) Engine() *engine.Engine { return d.eng() }

// WithFailingRecord is deps whose write of the setup's record is asked first:
// an error from fail fails it.
func WithFailingRecord(deps Deps, fail func() error) Deps { deps.failRecord = fail; return deps }

// WithStatusWaiting is deps that tell wait a status is about to wait.
func WithStatusWaiting(deps Deps, wait func()) Deps { deps.statusWaiting = wait; return deps }

// WithProving is deps that call proving before a placed workspace is proved.
func WithProving(deps Deps, proving func()) Deps { deps.proving = proving; return deps }

// WithoutLoopbackRemote is deps whose engine's remote is as the configuration names it.
func WithoutLoopbackRemote(deps Deps) Deps { deps.remote = nil; return deps }

// WithAfterClone is deps that call after when a clone has been made and before its record is kept.
func WithAfterClone(deps Deps, after func()) Deps { deps.afterClone = after; return deps }

// BusyReason is why the daemon is busy ("call", "process", "placing",
// "grace"), or "" when it is idle: the one decision GET /ping is made from.
func (d *Daemon) BusyReason() string { return d.busyReason() }
