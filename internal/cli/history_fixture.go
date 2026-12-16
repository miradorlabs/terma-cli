//go:build historyupload_qa

package cli

import (
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
)

func (app *App) EnableHistoryFixture(generation func() string) error {
	if generation == nil || generation() == "" {
		return errors.New("missing fixture generation")
	}
	app.historyFixture = generation
	return nil
}
func (app *App) checkHistoryFixture() error {
	generation := app.historyFixture
	home, err := os.UserHomeDir()
	if err != nil || generation == nil || generation() == "" || !filepath.IsAbs(home) || home == "/" ||
		app.stateDir != filepath.Join(home, "state") || app.dir != filepath.Join(home, "config") {
		return errors.New("history fixture requires an isolated home")
	}
	cfg, err := app.loadConfig()
	if err != nil || cfg.Environment != "dev" || cfg.ProfileEnvironment != "dev" || cfg.ServerKeySignIn || cfg.ProfileName != "default" || !fixtureEndpoint(cfg.AuthURL) || !fixtureEndpoint(cfg.OTLPURL) || !fixtureEndpoint(cfg.APIURL) || !fixtureEndpoint(cfg.AppURL) || !fixtureEndpoint(cfg.MCPURL) {
		return errors.New("history fixture requires isolated services")
	}

	return nil
}

func fixtureEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.User == nil && u.RawQuery == "" && u.Fragment == "" && net.ParseIP(u.Hostname()).IsLoopback()
}
