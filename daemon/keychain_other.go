//go:build !(darwin && cgo)

package daemon

// The macOS keychain is not in this build: it is built for macOS with cgo
// only. A configuration that names it is a fault (SecretsConfig.faults).

const keychainBuilt = false

// ErrKeychainUnavailable is the keychain that cannot be used just now. It is
// never returned by this build; it is here so that every build names it.
var ErrKeychainUnavailable = errKeychainUnavailable

func openKeychain() SecretSource { return nil }
