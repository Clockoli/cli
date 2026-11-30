package ai

import "errors"

// ErrLocalHermesInvalidMetadata identifies corrupt source metadata, not I/O,
// cancellation, or an error returned by a snapshot callback.
var ErrLocalHermesInvalidMetadata = errors.New("invalid Hermes metadata")
