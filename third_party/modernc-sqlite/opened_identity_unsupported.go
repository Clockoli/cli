//go:build !((darwin || linux || windows) && (amd64 || arm64))

package sqlite

const trustedMainVFSName = ""

// Unverified OS/architecture combinations must not claim a physical file ID.
func openedFileIdentity(_ *conn, _ uintptr) (FileIdentity, error) {
	return FileIdentity{}, ErrUnsupportedMainFile
}
