//go:build (freebsd && !amd64 && !arm64) || (openbsd && !amd64 && !arm64) || netbsd || dragonfly

package activitystore

import "context"

func (*Store) HermesPhysicalMarker(context.Context, string, CursorState) (string, bool, error) {
	return "", false, errUnsupported
}
func (*Store) RecordHermesPhysicalMarker(context.Context, string, CursorState, string) error {
	return errUnsupported
}
func (*Store) ConfirmHermesPhysicalMarker(context.Context, string, CursorState, string) error {
	return errUnsupported
}
