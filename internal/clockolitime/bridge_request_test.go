package clockolitime

import (
	"context"
	"errors"
	"github.com/Clockoli/cli/internal/privatefs"
	"github.com/Clockoli/cli/internal/testfs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func bridgeTestRoot(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return base
}
func bridgeTestRequest(t *testing.T, base, body string) {
	t.Helper()
	dir := filepath.Join(base, "clockoli", "bridge")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "request.json"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}
func TestBridgeRequestNewAndResumeAfterCancellation(t *testing.T) {
	base := bridgeTestRoot(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := awaitBridgeTransport(ctx, base, 5*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline: %v", err)
	}
	path := filepath.Join(base, "clockoli", "bridge", "request.json")
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || privatefs.Perm(path, info) != 0600 {
		t.Fatalf("request mode: %v %v", info, err)
	}
	m, err := transportExactFile(first, "version", "nonce")
	if err != nil {
		t.Fatal(err)
	}
	if string(m["version"]) != "1" || len(m["nonce"]) != 34 || !transportNonceRE.MatchString(string(m["nonce"])[1:33]) {
		t.Fatalf("invalid request schema: %s", first)
	}
	for _, p := range []string{filepath.Dir(path), filepath.Dir(filepath.Dir(path))} {
		i, e := os.Lstat(p)
		if e != nil || privatefs.Perm(p, i) != 0700 {
			t.Fatalf("directory mode: %v %v", i, e)
		}
	}
	cancelled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if _, err := awaitBridgeTransport(cancelled, base, time.Millisecond); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	second, err := os.ReadFile(path)
	if err != nil || string(second) != string(first) {
		t.Fatalf("pending request overwritten: %v", err)
	}
}
func TestBridgeRequestSelectedPrivateDirectory(t *testing.T) {
	base := bridgeTestRoot(t)
	if err := testfs.Chmod(base, 0700); err != nil {
		t.Fatal(err)
	}
	bridge := filepath.Join(base, "bridge")
	if err := os.Mkdir(bridge, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLOCKOLI_BRIDGE_DIR", bridge)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := AwaitBridgeTransport(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("explicit bridge request: %v", err)
	}
	if info, err := os.Stat(filepath.Join(bridge, "request.json")); err != nil || privatefs.Perm(filepath.Join(bridge, "request.json"), info) != 0600 {
		t.Fatalf("request not written to selected private directory: %v", err)
	}
}

func TestBridgeRequestSelectedDirectoryRejectsUnsafePath(t *testing.T) {
	for _, kind := range []string{"readable-parent", "readable-bridge", "symlink", "wrong-name"} {
		t.Run(kind, func(t *testing.T) {
			base := bridgeTestRoot(t)
			if err := testfs.Chmod(base, 0700); err != nil {
				t.Fatal(err)
			}
			bridge := filepath.Join(base, "bridge")
			if err := os.Mkdir(bridge, 0700); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "readable-parent":
				if err := testfs.Chmod(base, 0755); err != nil {
					t.Fatal(err)
				}
			case "readable-bridge":
				if err := testfs.Chmod(bridge, 0755); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				actualParent := filepath.Join(base, "actual")
				if err := os.Mkdir(actualParent, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(bridge, filepath.Join(actualParent, "bridge")); err != nil {
					t.Fatal(err)
				}
				link := filepath.Join(base, "selected")
				if err := os.Symlink(actualParent, link); err != nil {
					t.Fatal(err)
				}
				bridge = filepath.Join(link, "bridge")
			case "wrong-name":
				bridge = base
			}
			t.Setenv("CLOCKOLI_BRIDGE_DIR", bridge)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			if _, err := AwaitBridgeTransport(ctx); err == nil || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("unsafe selected bridge accepted: %v", err)
			}
			if _, err := os.Stat(filepath.Join(base, "bridge", "request.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("unsafe selected bridge created a request")
			}
		})
	}
}

func TestBridgeRequestCompleteAndExactMarker(t *testing.T) {
	root, _ := transportFixture(t)
	base := bridgeTestRoot(t)
	if err := os.Mkdir(filepath.Join(base, "clockoli"), 0700); err != nil {
		t.Fatal(err)
	}
	bridge := filepath.Join(base, "clockoli", "bridge")
	if err := testfs.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(root, bridge); err != nil {
		t.Fatal(err)
	}
	bridgeTestRequest(t, base, `{"version":1,"nonce":"`+transportNonce+`"}`+"\n")
	if _, err := LoadTransport(bridge, transportNonce); err != nil {
		t.Fatalf("fixture transport: %v", err)
	}
	snapshot, err := awaitBridgeTransport(context.Background(), base, time.Millisecond)
	if err != nil || snapshot.Repository.ID != 42 {
		t.Fatalf("complete: %v %+v", err, snapshot.Repository)
	}
	if _, err := os.Stat(filepath.Join(bridge, "request.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("completed request retained: %v", err)
	}
	bridgeTestRequest(t, base, `{"version":1,"nonce":"`+strings.Repeat("f", 32)+`"}`+"\n")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := awaitBridgeTransport(ctx, base, time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("accepted another nonce marker: %v", err)
	}
}
func TestBridgeRequestMalformedCompletionPreservesRequest(t *testing.T) {
	base := bridgeTestRoot(t)
	bridgeTestRequest(t, base, `{"version":1,"nonce":"`+transportNonce+`"}`+"\n")
	bridge := filepath.Join(base, "clockoli", "bridge")
	if err := os.WriteFile(filepath.Join(bridge, transportNonce+".complete.json"), []byte(`{"version":1,"nonce":"wrong","manifestSha256":"bad"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := awaitBridgeTransport(context.Background(), base, time.Millisecond)
	if err == nil || strings.Contains(err.Error(), base) {
		t.Fatalf("accepted or leaked malformed completion: %v", err)
	}
	if _, err := os.Stat(filepath.Join(bridge, "request.json")); err != nil {
		t.Fatalf("lost request: %v", err)
	}
}

func TestBridgeRequestRetryableStatusReturnsWithoutDeadline(t *testing.T) {
	base := bridgeTestRoot(t)
	bridgeTestRequest(t, base, `{"version":1,"nonce":"`+transportNonce+`"}`+"\n")
	bridge := filepath.Join(base, "clockoli", "bridge")
	status := `{"version":1,"nonce":"` + transportNonce + `","status":"retryable","reason":"local_work_pending"}` + "\n"
	if err := os.WriteFile(filepath.Join(bridge, transportNonce+".retryable.json"), []byte(status), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	if _, err := awaitBridgeTransport(ctx, base, time.Millisecond); !errors.Is(err, ErrBridgeRetryable) {
		t.Fatalf("expected prompt retryable result, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(bridge, "request.json")); err != nil {
		t.Fatalf("retry must preserve exact pending request: %v", err)
	}
}

func TestBridgeRequestRejectsForgedRetryableStatus(t *testing.T) {
	for name, value := range map[string]string{
		"other nonce":    `{"version":1,"nonce":"` + strings.Repeat("f", 32) + `","status":"retryable","reason":"local_work_pending"}` + "\n",
		"unknown reason": `{"version":1,"nonce":"` + transportNonce + `","status":"retryable","reason":"private-path"}` + "\n",
		"extra field":    `{"version":1,"nonce":"` + transportNonce + `","status":"retryable","reason":"local_work_pending","path":"secret"}` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			base := bridgeTestRoot(t)
			bridgeTestRequest(t, base, `{"version":1,"nonce":"`+transportNonce+`"}`+"\n")
			bridge := filepath.Join(base, "clockoli", "bridge")
			if err := os.WriteFile(filepath.Join(bridge, transportNonce+".retryable.json"), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
			defer cancel()
			if _, err := awaitBridgeTransport(ctx, base, time.Millisecond); errors.Is(err, ErrBridgeRetryable) || err == nil {
				t.Fatalf("forged status accepted: %v", err)
			}
		})
	}
}

func TestBridgeRequestRejectsMalformedAndUnsafePaths(t *testing.T) {
	for name, body := range map[string]string{"extra": `{"version":1,"nonce":"` + transportNonce + `","extra":1}` + "\n", "duplicate": `{"version":1,"nonce":"` + transportNonce + `","nonce":"` + transportNonce + `"}` + "\n", "uppercase": `{"version":1,"nonce":"` + strings.ToUpper(transportNonce) + `"}` + "\n", "oversize": strings.Repeat("x", 4096)} {
		t.Run(name, func(t *testing.T) {
			base := bridgeTestRoot(t)
			bridgeTestRequest(t, base, body)
			_, err := awaitBridgeTransport(context.Background(), base, time.Millisecond)
			if err == nil || strings.Contains(err.Error(), base) {
				t.Fatalf("malformed request accepted/leaked: %v", err)
			}
			b, _ := os.ReadFile(filepath.Join(base, "clockoli", "bridge", "request.json"))
			if string(b) != body {
				t.Fatal("mutated malformed request")
			}
		})
	}
	t.Run("symlink ancestor", func(t *testing.T) {
		base := bridgeTestRoot(t)
		target := bridgeTestRoot(t)
		if err := os.Symlink(target, filepath.Join(base, "clockoli")); err != nil {
			t.Fatal(err)
		}
		_, err := awaitBridgeTransport(context.Background(), base, time.Millisecond)
		if err == nil || strings.Contains(err.Error(), base) {
			t.Fatalf("symlink accepted/leaked: %v", err)
		}
	})
	t.Run("symlink bridge", func(t *testing.T) {
		base := bridgeTestRoot(t)
		target := bridgeTestRoot(t)
		os.Mkdir(filepath.Join(base, "clockoli"), 0700)
		if err := os.Symlink(target, filepath.Join(base, "clockoli", "bridge")); err != nil {
			t.Fatal(err)
		}
		_, err := awaitBridgeTransport(context.Background(), base, time.Millisecond)
		if err == nil {
			t.Fatal("symlink bridge accepted")
		}
	})
	t.Run("symlink request", func(t *testing.T) {
		base := bridgeTestRoot(t)
		bridgeTestRequest(t, base, `{"version":1,"nonce":"`+transportNonce+`"}`+"\n")
		path := filepath.Join(base, "clockoli", "bridge", "request.json")
		os.Rename(path, path+".old")
		os.Symlink(path+".old", path)
		if _, err := awaitBridgeTransport(context.Background(), base, time.Millisecond); err == nil {
			t.Fatal("symlink request accepted")
		}
	})
	t.Run("insecure permission", func(t *testing.T) {
		base := bridgeTestRoot(t)
		bridgeTestRequest(t, base, `{"version":1,"nonce":"`+transportNonce+`"}`+"\n")
		testfs.Chmod(filepath.Join(base, "clockoli", "bridge"), 0755)
		if _, err := awaitBridgeTransport(context.Background(), base, time.Millisecond); err == nil {
			t.Fatal("insecure directory accepted")
		}
		testfs.Chmod(filepath.Join(base, "clockoli", "bridge"), 0700)
		testfs.Chmod(filepath.Join(base, "clockoli", "bridge", "request.json"), 0644)
		if _, err := awaitBridgeTransport(context.Background(), base, time.Millisecond); err == nil {
			t.Fatal("insecure request accepted")
		}
	})
}

func TestExpiredCompletedRequestReissuesFreshChallenge(t *testing.T) {
	root, _ := transportFixture(t)
	base := bridgeTestRoot(t)
	bridge := filepath.Join(base, "clockoli", "bridge")
	if e := os.Mkdir(filepath.Dir(bridge), 0700); e != nil {
		t.Fatal(e)
	}
	if e := testfs.Chmod(root, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Rename(root, bridge); e != nil {
		t.Fatal(e)
	}
	bridgeTestRequest(t, base, `{"version":1,"nonce":"`+transportNonce+`"}`+"\n")
	old := time.Now().Add(-time.Hour)
	if e := os.Chtimes(filepath.Join(bridge, transportNonce+".complete.json"), old, old); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, e := awaitBridgeTransport(ctx, base, time.Millisecond); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal("accepted stale completion", e)
	}
	body, e := os.ReadFile(filepath.Join(bridge, "request.json"))
	if e != nil || strings.Contains(string(body), transportNonce) {
		t.Fatal("missing new nonce", e)
	}
}
