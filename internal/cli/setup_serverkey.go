package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/account/serverkey"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/setup"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

const serverKeyAuth = "server_key"

func (app *App) useServerKey(s *setup.Steps, ui *setupUI, org orgRef, project *string, insecure bool) {
	s.SignIn = func(ctx context.Context, cfg *config.Config) (*config.Config, error) {
		perms, err := app.serverKeySignIn(ctx, cfg, org)
		if err != nil {
			return nil, err
		}
		ui.Summary("Signed in", "server key "+keystore.Mask(cfg.APIKey)+" ("+cmp.Or(cfg.OrganizationName, cfg.OrganizationID)+")")
		var also []string
		if perms.Read {
			also = append(also, "read")
		}
		if perms.Write {
			also = append(also, "write")
		}
		if len(also) > 0 {
			ui.Caution("Server key", "it can also "+strings.Join(also, " and ")+
				" the project's data, and anything on this machine can use it: an Ingest-only key is enough")
		}
		return cfg, nil
	}
	s.SetupProjects = func(ctx context.Context, cfg *config.Config) (config.Policy, error) {
		if err := app.gateRoutingActivation(); err != nil {
			return config.Policy{}, err
		}
		baseline := app.loadSetupBaseline(cfg.ProfileName, sendas.NoPersonLane)
		cfg.ProjectID, *project = cfg.Project, cfg.Project
		pol, err := app.policies().FetchWithKey(ctx, cfg, cfg.APIKey)
		if err != nil {
			return config.Policy{}, err
		}
		if pol.Global() {
			pol.Mode, pol.Repositories = config.ModeRepo, nil
		}
		target := routing.Project{
			OrganizationID: cfg.OrganizationID,
			AuthURL:        cfg.AuthURL,
			ProjectID:      cfg.Project,
			Personal:       false,
			Policy:         pol,
		}
		var committed routing.State
		var switched bool
		err = app.withSetupGate(func() error {
			if err := app.checkSetupBaseline(cfg.ProfileName, sendas.NoPersonLane, baseline); err != nil {
				return err
			}
			if err := app.keepServerKey(cfg, insecure); err != nil {
				return err
			}
			var cerr error
			committed, switched, cerr = app.commitRoutingStateLocked(cfg.ProfileName, sendas.NoPersonLane, baseline, target)
			return cerr
		})
		if err != nil {
			return config.Policy{}, err
		}
		primary := committedPrimary(committed, target)
		if err := app.persistCommittedPolicies(committed); err != nil {
			return config.Policy{}, err
		}
		if err := config.MarkStateReady(app.stateDir); err != nil {
			return config.Policy{}, err
		}
		if switched || cfg.Policy.OrganizationID != primary.OrganizationID || cfg.Policy.AuthURL != primary.AuthURL || cfg.Policy.ProjectID != primary.ProjectID {
			if dir, derr := daemon.Dir(app.stateDir); derr == nil {
				daemon.Stop(dir)
			}
		}
		ui.policyFetched(*project, primary.Policy)
		return primary.Policy, nil
	}
	s.SpoolKey = func(_ context.Context, cfg *config.Config) {
		ui.OK("Hook events", "delivered with the server key "+keystore.Mask(cfg.APIKey))
		reportServerKeyStore(ui, cfg, insecure)
	}
}

func reportServerKeyStore(ui *setupUI, cfg *config.Config, insecure bool) {
	file := output.TildePath(keystore.FilePath(cfg.Dir))
	switch {
	case !keystore.StoredInFile(cfg.Dir, cfg.Project):
		ui.Summary("Server key", "in the system keychain")
	case insecure:
		ui.Summary("Server key", "in plain text in "+file+" (--insecure-storage)")
	default:
		ui.Caution("Server key", "in plain text in "+file+": no system keychain could be used")
	}
}

func (app *App) serverKeySignIn(ctx context.Context, cfg *config.Config, org orgRef) (keyPermissions, error) {
	notAKey := errors.New("TERMA_API_KEY is set, but not to a project server key (" + serverkey.Display + "…) — set one, or unset it to sign in as a person")
	if !serverkey.Is(cfg.APIKey) {
		return keyPermissions{}, notAKey
	}
	client, err := app.newClient(cfg)
	if err != nil {
		return keyPermissions{}, err
	}
	var id identityResponse
	if err := client.AuthGet(ctx, "/v1/whoami", nil, &id); err != nil {
		return keyPermissions{}, fmt.Errorf("check the server key in TERMA_API_KEY: %w", err)
	}
	known := ""
	if cfg.OrganizationID == id.OrganizationID {
		known = cfg.OrganizationName
	}
	switch {
	case id.AuthType != serverKeyAuth:
		return keyPermissions{}, notAKey
	case id.OrganizationID == "" || id.ProjectID == "":
		return keyPermissions{}, errors.New("the server key in TERMA_API_KEY belongs to no project — use a key minted for one project")
	case id.Permissions == nil || !id.Permissions.Ingest:
		return keyPermissions{}, errors.New("the server key in TERMA_API_KEY cannot send telemetry — use a key with the Ingest permission")
	case org.Name != "":
		return keyPermissions{}, fmt.Errorf("--org %s: under a server key, setup cannot look up an organization by name — pass its id, or leave --org out", org.Name)
	case org.ID != "" && org.ID != id.OrganizationID:
		return keyPermissions{}, fmt.Errorf("TERMA_API_KEY is set — its server key signs in to its own organization; unset it to sign in to %s as a person", org)
	case cfg.ProjectID != "" && !uuidPattern.MatchString(cfg.ProjectID):
		return keyPermissions{}, fmt.Errorf("--project %s: under a server key, setup cannot look up a project by name — pass its id, or leave --project out", cfg.ProjectID)
	case cfg.ProjectID != "" && cfg.ProjectID != id.ProjectID:
		return keyPermissions{}, fmt.Errorf("--project %s: the server key in TERMA_API_KEY is project %s's, the only project setup can set up with it — leave --project out", cfg.ProjectID, id.ProjectID)
	}
	cfg.OrganizationID, cfg.OrganizationName = id.OrganizationID, known
	cfg.Project, cfg.ServerKeySignIn, cfg.ServerKeyAuthURL = id.ProjectID, true, cfg.AuthURL
	cfg.ProfileEnvironment = cfg.Environment
	return *id.Permissions, nil
}

func (app *App) keepServerKey(cfg *config.Config, insecure bool) error {
	if _, err := keystore.Get(app.dir, cfg.Project); err != nil {
		return fmt.Errorf("read this project's current key (%w): unlock the system keychain, then run `terma setup` again", err)
	}
	was := config.InsecureStorage(app.dir)
	if err := config.UpdateFile(app.dir, func(file *config.File) { file.InsecureStorage = insecure }); err != nil {
		return err
	}
	if err := keystore.Set(app.dir, cfg.Project, cfg.APIKey, keystore.HostsOf(cfg)); err != nil {
		_ = config.UpdateFile(app.dir, func(file *config.File) { file.InsecureStorage = was })
		return fmt.Errorf("store the server key: %w", err)
	}
	if err := keystore.DeleteHarnessKeys(app.dir, cfg.Project); err != nil {
		return fmt.Errorf("store the server key: %w", err)
	}
	if err := auth.Relocate(app.dir); err != nil {
		return fmt.Errorf("move the sign-in credentials to where secrets are kept: %w", err)
	}
	if err := keystore.Relocate(app.dir); err != nil {
		return fmt.Errorf("move the project keys to where secrets are kept: %w", err)
	}
	if !insecure && (keystore.StoredInFile(app.dir, cfg.Project) || auth.StoredInFile(app.dir, cfg.ProfileName)) {
		if err := config.UpdateFile(app.dir, func(file *config.File) { file.InsecureStorage = true }); err != nil {
			return err
		}
	}
	return config.UpdateProfile(app.dir, cfg.ProfileName, func(p *config.Profile) { applyServerKey(p, cfg) })
}

func applyServerKey(p *config.Profile, cfg *config.Config) {
	if p.ServerKeySignIn && (p.Project != cfg.Project || p.OrganizationID != cfg.OrganizationID || p.ServerKeyAuthURL != cfg.AuthURL) {
		p.ServerKeyGeneration++
	}
	p.Account = ""
	p.SelectOrganization(cfg.OrganizationID, "")
	p.PinEnvironment(cfg.Environment)
	if p.Project != cfg.Project {
		p.ProjectName = ""
	}
	p.Project = cfg.Project
	p.SetServerKeySignIn(true, cfg.AuthURL)
}
