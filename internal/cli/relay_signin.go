package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type signInSource struct {
	cfg     *config.Config
	version string

	mu           sync.Mutex
	client       *api.Client
	sent         []sentToken
	accountMu    sync.Mutex
	account      string
	generation   uint64
	accountFiles [2]os.FileInfo
	accountRead  bool
	betweenReads func()
	beforeToken  func()
}

type sentToken struct{ token, session string }

const maxSentTokens = 16

func (s *signInSource) handedOut(token, session string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.IndexFunc(s.sent, func(t sentToken) bool { return t.token == token }); i >= 0 {
		return
	}
	s.sent = append(s.sent, sentToken{token, session})
	if len(s.sent) > maxSentTokens {
		s.sent = s.sent[len(s.sent)-maxSentTokens:]
	}
}

func (app *App) signInSource(cfg *config.Config) *signInSource {
	return &signInSource{cfg: cfg, version: app.version, beforeToken: app.beforeChunkToken}
}

func (s *signInSource) Account() string {
	account, _ := s.Lane()
	return account
}

func (s *signInSource) Lane() (account string, generation uint64) {
	s.accountMu.Lock()
	defer s.accountMu.Unlock()
	if s.accountRead && sameFiles(s.accountFiles, profileFiles(s.cfg.Dir)) {
		return s.account, s.generation
	}
	var gen uint64
	s.account, s.accountFiles = readLaneAsOne(s.cfg.Dir, 1, func() (lane string, settled bool) {
		lane, gen = s.readAccount()
		return lane, true
	})
	s.generation = gen
	s.accountRead = s.account != sendas.AccountUnreadable
	return s.account, s.generation
}

const maxLaneReads = 5

func readLaneAsOne(dir string, maxReads int, read func() (lane string, settled bool)) (lane string, files [2]os.FileInfo) {
	files = profileFiles(dir)
	lane, settled := read()
	for reads := 1; ; reads++ {
		now := profileFiles(dir)
		if settled && sameFiles(files, now) {
			return lane, files
		}
		if !unchanged(files[0], now[0]) {
			return sendas.AccountUnreadable, now
		}
		files = now
		if reads == maxReads {
			return sendas.AccountUnreadable, files
		}
		var again string
		if again, settled = read(); again != lane {
			return sendas.AccountUnreadable, files
		}
	}
}

func profileFiles(dir string) [2]os.FileInfo {
	return [2]os.FileInfo{statOrNil(config.Path(dir)), statOrNil(config.CredentialsPath(dir))}
}

func sameFiles(was, now [2]os.FileInfo) bool {
	return unchanged(was[0], now[0]) && unchanged(was[1], now[1])
}

func (s *signInSource) readAccount() (string, uint64) {
	file, err := config.LoadFile(s.cfg.Dir)
	if err != nil {
		return sendas.AccountUnreadable, 0
	}
	p := file.Profiles[s.cfg.ProfileName]
	if p == nil {
		p = &config.Profile{}
	}
	if p.ServerKeySignIn {
		_, gen := auth.AccountAt(s.cfg.Dir, s.cfg.ProfileName)
		return sendas.NoPersonLane, gen + p.ServerKeyGeneration
	}
	if s.betweenReads != nil {
		s.betweenReads()
	}
	account, gen := auth.AccountAt(s.cfg.Dir, s.cfg.ProfileName)
	return pairedLane(account, p.Account), gen + p.ServerKeyGeneration
}

func statOrNil(path string) os.FileInfo {
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	os.SameFile(info, info)
	return info
}

func unchanged(was, now os.FileInfo) bool {
	if was == nil || now == nil {
		return was == nil && now == nil
	}
	return os.SameFile(was, now) && was.ModTime().Equal(now.ModTime()) && was.Size() == now.Size()
}

func (s *signInSource) Token(ctx context.Context, account string) (string, error) {
	if s.beforeToken != nil {
		s.beforeToken()
	}
	ident, err := auth.LoadIdentity(s.cfg.Dir, s.cfg.ProfileName)
	switch {
	case errors.Is(err, auth.ErrNotLoggedIn):
		return "", nil
	case err != nil:
		return "", err
	case account == "" || auth.AccountKey(ident.AuthURL, ident.UserID) != account || ident.CheckEnvironment(s.cfg.AuthURL) != nil:
		return "", nil
	case !ident.RetiredAt.IsZero():
		return "", nil
	}
	client, err := s.clientFor(ident.SessionID)
	if errors.Is(err, auth.ErrNotLoggedIn) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if err := client.Refresh(ctx); errors.Is(err, auth.ErrNotLoggedIn) || errors.Is(err, auth.ErrSignInRetired) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	held := client.Credential()
	if held.SessionID != ident.SessionID || auth.AccountKey(held.AuthURL, held.UserID) != account || !held.RetiredAt.IsZero() {
		return "", nil
	}
	s.handedOut(held.AccessToken, held.SessionID)
	return held.AccessToken, nil
}

func (s *signInSource) clientFor(session string) (*api.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != nil && s.client.Credential().SessionID == session {
		return s.client, nil
	}
	plain := *s.cfg
	plain.APIKey = ""
	client, err := api.New(&plain, api.Options{Version: s.version})
	if err != nil {
		return nil, err
	}
	if client.Credential().SessionID != session {
		return nil, auth.ErrNotLoggedIn
	}
	s.client = client
	return client, nil
}

func (s *signInSource) Refused(ctx context.Context, token string) {
	s.mu.Lock()
	client := s.client
	s.mu.Unlock()
	if client != nil {
		_ = client.RefreshRefused(ctx, api.TokenSHA256(token))
	}
}

func (s *signInSource) Retired(token string) {
	s.mu.Lock()
	client := s.client
	session := ""
	if i := slices.IndexFunc(s.sent, func(t sentToken) bool { return t.token == token }); i >= 0 {
		session = s.sent[i].session
	}
	s.mu.Unlock()
	if client == nil {
		return
	}
	if held := client.Credential(); held.AccessToken == token || session != "" && held.SessionID == session {
		client.MarkRetired()
	}
}

func (app *App) bindRelay(engine *relay.Options, cfg *config.Config) {
	src := app.signInSource(cfg)
	engine.SignIn = src
	engine.HeartbeatSend = app.relayHeartbeat(src)
	engine.Installation = func() string { return config.StoredInstallationID(app.dir) }
	engine.HookLosses = func() map[string]int {
		losses, _ := spool.TakeNewLosses(filepath.Join(app.stateDir, spool.Dir))
		return losses
	}
}
