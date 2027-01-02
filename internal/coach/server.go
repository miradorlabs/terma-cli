package coach

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const (
	SourceOverride  = semconv.TermaGuideSourceOverride
	SourceServer    = semconv.TermaGuideSourceServer
	FormatMajor     = 1
	serverDir       = "server"
	maxEnvelopeSize = 512 << 10
	serverLockWait  = 2 * time.Second
)

var (
	accountKey      = regexp.MustCompile(`^[0-9a-f]{16}$`)
	ErrSuperseded   = errors.New("the signed-in account changed while the coach guide was downloading")
	errBadEnvelope  = errors.New("the server coach guide does not match what it claims to be")
	errNotAnAccount = errors.New("not an account key")
)

type Envelope struct {
	Account     string    `json:"account"`
	Env         string    `json:"env"`
	GuideID     string    `json:"guide_id"`
	Version     int       `json:"version"`
	FormatMajor int       `json:"format_major"`
	ETag        string    `json:"etag"`
	SHA256      string    `json:"sha256"`
	FetchedAt   time.Time `json:"fetched_at"`
	Body        string    `json:"body"`
}

func ServerPath(stateDir, account string) string {
	return filepath.Join(stateDir, DirName, serverDir, account+".json")
}

func serverLock(stateDir string) string { return filepath.Join(stateDir, DirName, serverDir) }

func sumOf(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func (e Envelope) doc() (Doc, error) {
	if !accountKey.MatchString(e.Account) || e.FormatMajor != FormatMajor || e.SHA256 != sumOf(e.Body) {
		return Doc{}, errBadEnvelope
	}
	d, err := Parse([]byte(e.Body))
	if err != nil {
		return Doc{}, err
	}
	if d.ID != e.GuideID || d.Version != e.Version {
		return Doc{}, errBadEnvelope
	}
	d.Source = SourceServer
	return d, nil
}

func ReadEnvelope(stateDir, account string) (Envelope, Doc, bool) {
	if stateDir == "" || !accountKey.MatchString(account) {
		return Envelope{}, Doc{}, false
	}
	path := ServerPath(stateDir, account)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxEnvelopeSize {
		return Envelope{}, Doc{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Envelope{}, Doc{}, false
	}
	var e Envelope
	if json.Unmarshal(data, &e) != nil || e.Account != account {
		return Envelope{}, Doc{}, false
	}
	d, err := e.doc()
	if err != nil {
		return Envelope{}, Doc{}, false
	}
	return e, d, true
}

func Publish(stateDir string, e Envelope, still func() bool) error {
	if stateDir == "" {
		return errors.New("no state directory")
	}
	if !accountKey.MatchString(e.Account) {
		return errNotAnAccount
	}
	e.SHA256 = sumOf(e.Body)
	if _, err := e.doc(); err != nil {
		return err
	}
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return flock.Locked(serverLock(stateDir), serverLockWait, func() error {
		if still != nil && !still() {
			return ErrSuperseded
		}
		path := ServerPath(stateDir, e.Account)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		return config.WriteFileAtomic(path, data, 0o600)
	})
}

func WipeServer(stateDir, keep string) error {
	if stateDir == "" {
		return nil
	}
	dir := filepath.Join(stateDir, DirName, serverDir)
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return flock.Locked(serverLock(stateDir), serverLockWait, func() error {
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errors.New("coach server path is not a directory")
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		var errs []error
		for _, e := range entries {
			if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			if keep != "" && e.Name() == keep+".json" {
				continue
			}
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				errs = append(errs, err)
			}
		}
		return errors.Join(errs...)
	})
}
