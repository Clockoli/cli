package activitycollect

import "errors"

// ErrNativeResourceDeferred means independent verified measurements were
// committed, but conflicting native telemetry could not be allocated.
var ErrNativeResourceDeferred = errors.New("conflicting native resource measurements deferred")
