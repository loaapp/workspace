package cli

import "github.com/loaapp/workspace/daemon"

// OpenSecretsWith makes the secret commands open their source with open, until
// the returned function is called. For tests that cannot use the default
// source: it is not parallel-safe.
func OpenSecretsWith(open func(daemon.Config) (daemon.SecretSource, error)) (restore func()) {
	old := openSecretSource
	openSecretSource = open
	return func() { openSecretSource = old }
}
