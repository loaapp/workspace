//go:build !linux && !darwin

package files

// renameNoReplace renames from to to where nothing is at to. This platform
// offers no rename that refuses to replace, so it is renameIfAbsent.
func renameNoReplace(from, to string) error { return renameIfAbsent(from, to) }
