package clockolitime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Clockoli/cli/internal/privatefs"
	"io"
	"os"
	"path/filepath"

	"time"
)

var errBridgeRequest = errors.New("Clockoli bridge request unavailable")

// ErrBridgeRetryable means the extension explicitly deferred the exact nonce.
// The pending request remains intact; this is not a completed time snapshot.
var ErrBridgeRetryable = errors.New("Clockoli bridge snapshot retryable")

func bridgeRetryableStatus(root *os.Root, nonce string) error {
	name := nonce + ".retryable.json"
	if _, err := root.Lstat(name); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return errBridgeRequest
	}
	f, err := checkedFile(root, name, "")
	if err != nil {
		return errBridgeRequest
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || privatefs.Perm(filepath.Join(root.Name(), name), info) != 0600 || info.Size() < 1 || info.Size() > 256 {
		return errBridgeRequest
	}
	body, err := io.ReadAll(io.LimitReader(f, 257))
	if err != nil || int64(len(body)) != info.Size() {
		return errBridgeRequest
	}
	raw, err := transportExactFile(body, "version", "nonce", "status", "reason")
	if err != nil || string(raw["version"]) != "1" || string(raw["status"]) != `"retryable"` || string(raw["nonce"]) != `"`+nonce+`"` {
		return errBridgeRequest
	}
	var reason string
	if json.Unmarshal(raw["reason"], &reason) != nil {
		return errBridgeRequest
	}
	switch reason {
	case "access_unavailable", "state_unavailable", "local_work_pending", "snapshot_unavailable", "local_state_changed", "partial_output_blocked", "unavailable":
		return ErrBridgeRetryable
	default:
		return errBridgeRequest
	}
}

// AwaitBridgeTransport requests one sealed export from the locally selected
// Clockoli extension bridge. The extension must already have been granted this
// folder in Options; this helper does not launch a browser or read GitHub.
// A cancelled wait leaves request.json intact so the next call resumes it.
func AwaitBridgeTransport(ctx context.Context) (TransportSnapshot, error) {
	if bridgePath, selected := os.LookupEnv("CLOCKOLI_BRIDGE_DIR"); selected {
		return awaitBridgeTransportDirectory(ctx, bridgePath, 100*time.Millisecond)
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return TransportSnapshot{}, errBridgeRequest
	}
	return awaitBridgeTransport(ctx, base, 100*time.Millisecond)
}

func bridgePrivateChild(parent *os.Root, name string) (*os.Root, error) {
	if err := parent.Mkdir(name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, errBridgeRequest
	}
	child, err := checkedChild(parent, name, "")
	if err != nil {
		return nil, errBridgeRequest
	}
	info, err := child.Stat(".")
	if err != nil || privatefs.Perm(child.Name(), info) != 0700 {
		child.Close()
		return nil, errBridgeRequest
	}
	return child, nil
}
func bridgeSyncDir(root *os.Root) error {
	f, err := root.Open(".")
	if err != nil {
		return errBridgeRequest
	}
	defer f.Close()
	if err := privatefs.SyncDirectory(f); err != nil {
		return errBridgeRequest
	}
	return nil
}
func bridgeReadRequest(root *os.Root) (string, os.FileInfo, error) {
	f, err := checkedFile(root, "request.json", "")
	if err != nil {
		return "", nil, errBridgeRequest
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || privatefs.Perm(filepath.Join(root.Name(), "request.json"), info) != 0600 || info.Size() > 128 || info.Size() < 1 {
		return "", nil, errBridgeRequest
	}
	b, err := io.ReadAll(io.LimitReader(f, 129))
	if err != nil || int64(len(b)) != info.Size() {
		return "", nil, errBridgeRequest
	}
	raw, err := transportExactFile(b, "version", "nonce")
	if err != nil {
		return "", nil, errBridgeRequest
	}
	if string(raw["version"]) != "1" {
		return "", nil, errBridgeRequest
	}
	var nonce string
	if json.Unmarshal(raw["nonce"], &nonce) != nil || !transportNonceRE.MatchString(nonce) {
		return "", nil, errBridgeRequest
	}
	return nonce, info, nil
}
func bridgePendingRequest(root *os.Root) (string, os.FileInfo, error) {
	if _, err := root.Lstat("request.json"); err == nil {
		return bridgeReadRequest(root)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", nil, errBridgeRequest
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", nil, errBridgeRequest
	}
	nonce := hex.EncodeToString(random[:])
	f, err := root.OpenFile("request.json", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return bridgeReadRequest(root)
	}
	if err != nil {
		return "", nil, errBridgeRequest
	}
	// Never publish a partial request after a failed write. The exclusive create
	// ensures a concurrent caller cannot overwrite an existing pending request.
	body := []byte(`{"version":1,"nonce":"` + nonce + `"}` + "\n")
	_, err = f.Write(body)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = root.Remove("request.json")
		return "", nil, errBridgeRequest
	}
	if err = bridgeSyncDir(root); err != nil {
		return "", nil, errBridgeRequest
	}
	return bridgeReadRequest(root)
}
func awaitBridgeTransport(ctx context.Context, configDir string, interval time.Duration) (TransportSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return TransportSnapshot{}, err
	}
	if configDir == "" || interval <= 0 {
		return TransportSnapshot{}, errBridgeRequest
	}
	// Anchor every descent to directory handles; reject symlinked ancestors as
	// well as symlinked private Clockoli/bridge descendants.
	config, err := authorizedRoot(configDir)
	if err != nil {
		return TransportSnapshot{}, errBridgeRequest
	}
	defer config.Close()
	private, err := bridgePrivateChild(config, "clockoli")
	if err != nil {
		return TransportSnapshot{}, err
	}
	defer private.Close()
	bridge, err := bridgePrivateChild(private, "bridge")
	if err != nil {
		return TransportSnapshot{}, err
	}
	defer bridge.Close()
	if err = bridgeSyncDir(private); err != nil {
		return TransportSnapshot{}, err
	}
	return awaitBridgeReady(ctx, bridge, filepath.Join(configDir, "clockoli", "bridge"), interval)
}

// An explicit local bridge changes only the transport directory. Agent
// discovery, consent, keys, and the attribution store retain their defaults.
// The caller supplies the canonical path: a symlinked ancestor (including
// macOS /tmp) is rejected by authorizedRoot rather than silently followed.
func awaitBridgeTransportDirectory(ctx context.Context, bridgePath string, interval time.Duration) (TransportSnapshot, error) {
	if ctx == nil || ctx.Err() != nil || !filepath.IsAbs(bridgePath) || filepath.Clean(bridgePath) != bridgePath || filepath.Base(bridgePath) != "bridge" || interval <= 0 {
		return TransportSnapshot{}, errBridgeRequest
	}
	return withExplicitBridge(bridgePath, func(bridge *os.Root) (TransportSnapshot, error) {
		return awaitBridgeReady(ctx, bridge, bridgePath, interval)
	})
}

// PrefetchBridgeRequest only queues or resumes the usual request for an
// explicitly configured local bridge. AwaitBridgeTransport still owns all
// nonce, scope and integrity checks, and is the only consumer of the reply.
func PrefetchBridgeRequest() {
	path := os.Getenv("CLOCKOLI_BRIDGE_DIR")
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Base(path) != "bridge" {
		return
	}
	_, _ = withExplicitBridge(path, func(b *os.Root) (TransportSnapshot, error) {
		_, _, e := bridgePendingRequest(b)
		return TransportSnapshot{}, e
	})
}

func withExplicitBridge(bridgePath string, fn func(*os.Root) (TransportSnapshot, error)) (TransportSnapshot, error) {
	parent, err := authorizedRoot(filepath.Dir(bridgePath))
	if err != nil {
		return TransportSnapshot{}, errBridgeRequest
	}
	defer parent.Close()
	info, err := parent.Stat(".")
	if err != nil || privatefs.Perm(parent.Name(), info) != 0700 {
		return TransportSnapshot{}, errBridgeRequest
	}
	bridge, err := checkedChild(parent, "bridge", "")
	if err != nil {
		return TransportSnapshot{}, errBridgeRequest
	}
	defer bridge.Close()
	info, err = bridge.Stat(".")
	if err != nil || privatefs.Perm(bridge.Name(), info) != 0700 {
		return TransportSnapshot{}, errBridgeRequest
	}
	return fn(bridge)
}

func awaitBridgeReady(ctx context.Context, bridge *os.Root, bridgePath string, interval time.Duration) (TransportSnapshot, error) {
	nonce, requestInfo, err := bridgePendingRequest(bridge)
	if err != nil {
		return TransportSnapshot{}, err
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return TransportSnapshot{}, err
		}
		marker, err := bridge.Lstat(nonce + ".complete.json")
		if err == nil {
			if !marker.Mode().IsRegular() {
				return TransportSnapshot{}, errBridgeRequest
			}
			snapshot, err := LoadTransport(bridgePath, nonce)
			if err != nil {
				return TransportSnapshot{}, errBridgeRequest
			}
			if err := ctx.Err(); err != nil {
				return TransportSnapshot{}, err
			}
			// Only retire the exact request this call observed, after full validation.
			current, err := bridge.Lstat("request.json")
			if err != nil || !os.SameFile(requestInfo, current) {
				return TransportSnapshot{}, errBridgeRequest
			}
			if err = bridge.Remove("request.json"); err != nil {
				return TransportSnapshot{}, errBridgeRequest
			}
			if err = bridgeSyncDir(bridge); err != nil {
				return TransportSnapshot{}, errBridgeRequest
			}
			// A browser may have answered a previous wake before the process
			// exited. Consume its exact validated marker, but do not use a
			// stale actor or catalog as the basis for a new inference.
			if age := time.Since(marker.ModTime()); age > 15*time.Minute || age < 0 {
				nonce, requestInfo, err = bridgePendingRequest(bridge)
				if err != nil {
					return TransportSnapshot{}, err
				}
				continue
			}
			return snapshot, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return TransportSnapshot{}, errBridgeRequest
		}
		if err := bridgeRetryableStatus(bridge, nonce); err != nil {
			return TransportSnapshot{}, err
		}
		select {
		case <-ctx.Done():
			return TransportSnapshot{}, ctx.Err()
		case <-ticker.C:
		}
	}
}
