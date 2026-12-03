package relayexport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

func Native(h harness.Harness, cfg agents.RelayConfig) (agents.RelayResult, error) {
	return agents.RelayResult{}, h.Connect(harness.Exporter{Endpoint: cfg.Endpoint, APIKey: cfg.Token, Signals: harness.AllSignals}, true)
}

func Unnative(h harness.Harness) (agents.RelayResult, error) {
	result, err := h.Disconnect()
	if err != nil || result.Removed+result.Restored+len(result.Skipped) == 0 {
		return agents.RelayResult{}, err
	}
	path, err := h.ConfigPath()
	if err != nil {
		return agents.RelayResult{}, err
	}
	var out agents.RelayResult
	if result.Removed+result.Restored > 0 {
		out.Paths = []string{path}
	}
	for _, key := range result.Skipped {
		out.Notes = append(out.Notes, fmt.Sprintf("Did not restore %s in %s: it was changed after setup. Check it holds what you want.",
			key, output.TildePath(path)))
	}
	return out, nil
}

func WithTemplateLock(path string, fn func() error) error {
	key, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		key = filepath.Clean(path)
	}
	for cur, tail := key, []string(nil); ; {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			key = resolved
			break
		}
		if parent := filepath.Dir(cur); parent == cur {
			break
		} else {
			tail, cur = append(tail, filepath.Base(cur)), parent
		}
	}
	sum := sha256.Sum256([]byte(key))
	ctx, cancel := context.WithTimeout(context.Background(), harness.RecordLockWait)
	defer cancel()
	unlock, err := flock.Lock(ctx, filepath.Join(os.TempDir(), "terma-template-"+hex.EncodeToString(sum[:16])+".lock"))
	if err != nil {
		return err
	}
	defer unlock()
	return fn()
}

func WriteOwn(path string, data []byte, perm fs.FileMode) error {
	return WithTemplateLock(path, func() error {
		writePath, _, err := config.ResolveWritePath(path)
		if err != nil {
			return err
		}
		return config.WriteExternalFile(path, writePath, data, perm)
	})
}

func RemoveOwn(path string, lockPaths ...string) (agents.RelayResult, error) {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return agents.RelayResult{}, nil
	}
	lockKey := path
	if len(lockPaths) > 0 && lockPaths[0] != "" {
		lockKey = lockPaths[0]
	}
	var removed bool
	err := WithTemplateLock(lockKey, func() error {
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return config.WrapReadOnly(path, err)
		}
		if !info.IsDir() {
			if err := config.RemoveExternalFile(path); err != nil {
				return err
			}
			removed = true
			return nil
		}
		if procinfo.WriteDenied(path) || procinfo.WriteDenied(filepath.Dir(path)) {
			return &config.ReadOnlyError{Path: path, Err: fs.ErrPermission}
		}
		if err := os.RemoveAll(path); err != nil {
			return config.WrapReadOnly(path, err)
		}
		removed = true
		return nil
	})
	if err != nil || !removed {
		return agents.RelayResult{}, err
	}
	return agents.RelayResult{Paths: []string{path}}, nil
}

func RefreshTemplate(path string, render func(existing []byte) ([]byte, bool, error)) (string, bool, error) {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return path, false, nil
	}
	var changed bool
	err := WithTemplateLock(path, func() error {
		info, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		next, ok, err := render(data)
		if err != nil || !ok || bytes.Equal(next, data) {
			return err
		}
		writePath, _, err := config.ResolveWritePath(path)
		if err != nil {
			return err
		}
		if err := config.WriteExternalFile(path, writePath, next, info.Mode().Perm()); err != nil {
			return err
		}
		changed = true
		return nil
	})
	return path, changed, err
}

func NativePointed(h harness.Harness, addr string) bool {
	st, err := h.Status()
	if err != nil || !st.Connected {
		return false
	}
	ep := strings.TrimRight(st.Endpoint, "/")
	return ep == "http://"+addr || strings.HasPrefix(ep, "http://"+addr+"/")
}

func Headers(cfg agents.RelayConfig) map[string]string {
	return map[string]string{"Authorization": "Bearer " + cfg.Token}
}

type Own struct{}

func (Own) RelayPointed(string) (bool, bool) { return false, false }

func WithoutRelayToken(value, relayEndpoint string) string {
	u, err := url.Parse(value)
	relay, rerr := url.Parse(relayEndpoint)
	if err != nil || rerr != nil || u.Host == "" || u.Host != relay.Host {
		return value
	}
	segments := strings.SplitN(strings.TrimPrefix(u.Path, "/"), "/", 2)
	if segments[0] == "" {
		return value
	}
	segments[0] = "***"
	return u.Scheme + "://" + u.Host + "/" + strings.Join(segments, "/")
}

func OthersCanWrite(path string) bool {
	info, err := os.Stat(path)
	return err == nil && runtime.GOOS != "windows" && info.Mode().Perm()&0o022 != 0
}
