package config

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/flock"
)

const SetupDir = "setup"

const (
	DefaultProfile = "default"

	configFileName            = "config.json"
	credentialsFileName       = "user-credentials.json"
	legacyCredentialsFileName = "credentials.json"
	dirName                   = "terma"
)

const PersonalProjectName = "Personal"

type Profile struct {
	Environment         string   `json:"environment,omitempty"`
	APIURL              string   `json:"api_url,omitempty"`
	AuthURL             string   `json:"auth_url,omitempty"`
	AppURL              string   `json:"app_url,omitempty"`
	OTLPURL             string   `json:"otlp_url,omitempty"`
	OrganizationID      string   `json:"organization_id,omitempty"`
	OrganizationName    string   `json:"organization_name,omitempty"`
	Account             string   `json:"account,omitempty"`
	Harnesses           []string `json:"harnesses,omitempty"`
	Project             string   `json:"project,omitempty"`
	ProjectName         string   `json:"project_name,omitempty"`
	ServerKeySignIn     bool     `json:"server_key_sign_in,omitempty"`
	ServerKeyAuthURL    string   `json:"server_key_auth_url,omitempty"`
	ServerKeyGeneration uint64   `json:"server_key_generation,omitempty"`
}

func (p *Profile) SetServerKeySignIn(on bool, authURL string) {
	if p.ServerKeySignIn != on {
		p.ServerKeyGeneration++
	}
	p.ServerKeySignIn, p.ServerKeyAuthURL = on, authURL
}

func (p *Profile) SelectOrganization(id, name string) {
	if p.OrganizationID != id {
		p.OrganizationName = ""
		p.Project, p.ProjectName = "", ""
	}
	p.OrganizationID = id
	if name != "" {
		p.OrganizationName = name
	}
}

func (p *Profile) PinEnvironment(env string) {
	if env == EnvProd {
		env = ""
	}
	p.Environment = env
}

type File struct {
	ActiveProfile            string              `json:"active_profile"`
	Profiles                 map[string]*Profile `json:"profiles"`
	AutoUpdate               *bool               `json:"auto_update,omitempty"`
	InsecureStorage          bool                `json:"insecure_storage,omitempty"`
	HistoryMaxRate           string              `json:"history_max_rate,omitempty"`
	HistoryBackgroundMaxRate string              `json:"history_background_max_rate,omitempty"`
}

type Config struct {
	Dir                string
	StateDir           string
	ProfileName        string
	Environment        string
	ProfileEnvironment string
	APIURL             string
	AuthURL            string
	AppURL             string
	OTLPURL            string
	MCPURL             string

	OrganizationID   string
	OrganizationName string
	ProjectID        string
	Account          string

	Harnesses        []string
	Project          string
	ProjectName      string
	ServerKeySignIn  bool
	ServerKeyAuthURL string

	Policy Policy

	HistoryMaxRate           string
	HistoryBackgroundMaxRate string

	APIKey string `json:"-"`
}

type Overrides struct {
	Profile   string
	Env       string
	APIURL    string
	AuthURL   string
	AppURL    string
	OTLPURL   string
	ProjectID string
}

func Load(dir, stateDir string, o Overrides) (*Config, error) {
	file, err := LoadFile(dir)
	if err != nil {
		return nil, err
	}

	name := cmp.Or(o.Profile, os.Getenv("TERMA_PROFILE"), file.ActiveProfile, DefaultProfile)
	profile := file.Profiles[name]
	if profile == nil {
		profile = &Profile{}
	}

	envName := cmp.Or(o.Env, os.Getenv("TERMA_ENV"), profile.Environment, EnvProd)
	defaults, err := EndpointsFor(envName)
	if err != nil {
		return nil, err
	}

	cfg := &Config{
		Dir:                dir,
		StateDir:           stateDir,
		ProfileName:        name,
		Environment:        envName,
		ProfileEnvironment: cmp.Or(profile.Environment, EnvProd),
		APIURL:             strings.TrimRight(cmp.Or(o.APIURL, os.Getenv("TERMA_API_URL"), profile.APIURL, defaults.APIURL), "/"),
		AuthURL:            strings.TrimRight(cmp.Or(o.AuthURL, os.Getenv("TERMA_AUTH_URL"), profile.AuthURL, defaults.AuthURL), "/"),
		AppURL:             strings.TrimRight(cmp.Or(o.AppURL, os.Getenv("TERMA_APP_URL"), profile.AppURL, defaults.AppURL), "/"),
		OTLPURL:            strings.TrimRight(cmp.Or(o.OTLPURL, os.Getenv("TERMA_OTLP_URL"), profile.OTLPURL, defaults.OTLPURL), "/"),
		MCPURL:             strings.TrimRight(cmp.Or(os.Getenv("TERMA_MCP_URL"), defaults.MCPURL), "/"),
		OrganizationID:     cmp.Or(os.Getenv("TERMA_ORGANIZATION_ID"), profile.OrganizationID),
		OrganizationName:   profile.OrganizationName,
		Account:            profile.Account,
		ProjectID:          cmp.Or(o.ProjectID, os.Getenv("TERMA_PROJECT_ID")),
		Harnesses:          profile.Harnesses,
		Project:            profile.Project,
		ProjectName:        profile.ProjectName,
		ServerKeySignIn:    profile.ServerKeySignIn,
		ServerKeyAuthURL:   profile.ServerKeyAuthURL,
		Policy:             DefaultPolicy(),
		APIKey:             strings.TrimSpace(os.Getenv("TERMA_API_KEY")),

		HistoryMaxRate:           strings.TrimSpace(file.HistoryMaxRate),
		HistoryBackgroundMaxRate: strings.TrimSpace(file.HistoryBackgroundMaxRate),
	}
	switch stored, ok, err := ReadPolicy(stateDir, profile.Project); {
	case err != nil || ok && !stored.AppliesTo(cfg.OrganizationID, cfg.AuthURL):
		cfg.Policy = NoPolicy("", "")
	case ok:
		cfg.Policy = stored
	}

	for _, endpoint := range []struct{ name, value string }{
		{"api", cfg.APIURL},
		{"auth", cfg.AuthURL},
		{"app", cfg.AppURL},
		{"otlp", cfg.OTLPURL},
	} {
		if err := validateEndpoint(endpoint.name, endpoint.value); err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

func (c *Config) CheckMCPURL() error { return validateEndpoint("mcp", c.MCPURL) }

func validateEndpoint(name, raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid %s URL %q: %w", name, raw, err)
	}
	if u.Host == "" {
		return fmt.Errorf("invalid %s URL %q: missing host", name, raw)
	}

	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(u.Hostname()) {
			return nil
		}
		return fmt.Errorf(
			"refusing to use %s URL %q: http would send your credentials in cleartext — use https (http is allowed only for localhost)",
			name, raw)
	default:
		return fmt.Errorf("invalid %s URL %q: scheme must be https", name, raw)
	}
}

func isLoopbackHost(host string) bool {
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	if host != "localhost" {
		return false
	}
	addrs, err := net.LookupHost(host)
	if err != nil {
		return true
	}
	for _, a := range addrs {
		ip := net.ParseIP(a)
		if ip == nil || !ip.IsLoopback() {
			return false
		}
	}
	return len(addrs) > 0
}

func InsecureStorage(dir string) bool {
	f, err := LoadFile(dir)
	return err == nil && f.InsecureStorage
}

func LoadFile(dir string) (*File, error) {
	path := Path(dir)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return &File{ActiveProfile: DefaultProfile, Profiles: map[string]*Profile{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	var file File
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if file.Profiles == nil {
		file.Profiles = map[string]*Profile{}
	}
	if file.ActiveProfile == "" {
		file.ActiveProfile = DefaultProfile
	}
	return &file, nil
}

func SaveFile(dir string, file *File) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(Path(dir), append(data, '\n'), 0o600)
}

func UpdateProfile(dir, name string, mutate func(*Profile)) error {
	return UpdateFile(dir, func(file *File) {
		if name == "" {
			name = file.ActiveProfile
		}
		profile := file.Profiles[name]
		if profile == nil {
			profile = &Profile{}
		}
		mutate(profile)
		file.Profiles[name] = profile
	})
}

func UpdateFile(dir string, mutate func(*File)) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	unlock, err := flock.Lock(ctx, filepath.Join(dir, configFileName+".lock"))
	if err != nil {
		return err
	}
	defer unlock()
	file, err := LoadFile(dir)
	if err != nil {
		return err
	}
	mutate(file)
	return SaveFile(dir, file)
}

func Dir() (string, error) {
	if custom := os.Getenv("TERMA_CONFIG_DIR"); custom != "" {
		return custom, nil
	}
	return userDir("XDG_CONFIG_HOME", "APPDATA", ".config")
}

func StateDir() (string, error) {
	for _, key := range []string{"TERMA_STATE_DIR", "TERMA_CONFIG_DIR"} {
		if custom := os.Getenv(key); custom != "" {
			return custom, nil
		}
	}
	return DefaultStateDir()
}

func DefaultStateDir() (string, error) {
	return userDir("XDG_STATE_HOME", "LOCALAPPDATA", ".local", "state")
}

func userDir(xdg, windows string, rel ...string) (string, error) {
	if dir := os.Getenv(xdg); dir != "" {
		return filepath.Join(dir, dirName), nil
	}
	if dir := os.Getenv(windows); dir != "" && runtime.GOOS == "windows" {
		return filepath.Join(dir, dirName), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(append(append([]string{home}, rel...), dirName)...), nil
}

func Path(dir string) string { return filepath.Join(dir, configFileName) }

func CredentialsPath(dir string) string { return filepath.Join(dir, credentialsFileName) }

func LegacyCredentialsPath(dir string) string { return filepath.Join(dir, legacyCredentialsFileName) }

func (c *Config) SendsToUserProfile() bool {
	overridden := c.APIKey != "" || c.ProjectID != "" && c.ProjectID != c.Project
	return !overridden && sendsToUserProfile(c.ServerKeySignIn, c.Project, c.ProjectName)
}

func (p *Profile) SendsToUserProfile() bool {
	return sendsToUserProfile(p.ServerKeySignIn, p.Project, p.ProjectName)
}

func sendsToUserProfile(serverKey bool, project, projectName string) bool {
	return !serverKey && project != "" && projectName == PersonalProjectName
}
