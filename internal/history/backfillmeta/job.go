package backfillmeta

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
)

const (
	DesiredRunning = "running"
	DesiredPaused  = "paused"
	DesiredIdle    = "idle"
)

const jobLockWait = 5 * time.Second

type Job struct {
	FirstGeneration  uint64            `json:"first_generation,omitempty"`
	Generation       uint64            `json:"generation"`
	Account          string            `json:"account"`
	Profile          string            `json:"profile"`
	Environment      string            `json:"environment,omitempty"`
	ExpectUser       string            `json:"expect_user,omitempty"`
	ServerKey        bool              `json:"server_key,omitempty"`
	ServerKeyProject string            `json:"server_key_project,omitempty"`
	ServerKeyAuthURL string            `json:"server_key_auth_url,omitempty"`
	DiscoveryEnv     map[string]string `json:"discovery_env,omitempty"`
	DiscoveryHome    string            `json:"discovery_home,omitempty"`
	DiscoveryCwd     string            `json:"discovery_cwd,omitempty"`
	DesiredState     string            `json:"desired_state"`
	FullWindow       bool              `json:"full_window,omitempty"`
	DesiredSince     string            `json:"desired_since,omitempty"`
	ActiveWindow     string            `json:"active_window,omitempty"`
	RetryFailed      bool              `json:"retry_failed,omitempty"`
	OfflineWait      string            `json:"offline_wait,omitempty"`
	Harnesses        []string          `json:"harnesses,omitempty"`
	MaxRate          string            `json:"max_rate,omitempty"`
	NextAttemptAt    time.Time         `json:"next_attempt_at,omitzero"`
	WaitState        string            `json:"wait_state,omitempty"`
	OfflineDeferrals map[string]int    `json:"offline_deferrals,omitempty"`
	Refused          Refusal           `json:"refused,omitzero"`
	QueuedAt         time.Time         `json:"queued_at,omitzero"`
	UpdatedAtNS      int64             `json:"updated_at_ns"`
}

type Refusal struct {
	Since  time.Time         `json:"since"`
	Reason string            `json:"reason"`
	Whole  bool              `json:"whole,omitempty"`
	By     map[string]string `json:"by,omitempty"`
}

type savedJob struct {
	Job
	NetworkWait string `json:"network_wait,omitempty"`
}

func LoadJob(stateDir, account, profile string) (Job, bool, error) {
	root, err := Root(stateDir, account, profile)
	if err != nil {
		return Job{}, false, err
	}
	return loadJobAt(root, account, profile)
}

func loadJobAt(root, account, profile string) (Job, bool, error) {
	path := filepath.Join(root, JobFile)
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	var saved savedJob
	if err := json.Unmarshal(b, &saved); err != nil {
		return Job{}, false, fmt.Errorf("parse %s: %w", path, err)
	}
	j := saved.Job
	if Waiting(saved.NetworkWait) {
		j.WaitState = saved.NetworkWait
	}
	if j.Account != account || j.Profile != profile {
		return Job{}, false, fmt.Errorf("%s identity mismatch", path)
	}
	return j, true, nil
}

func JobExists(stateDir, account, profile string) bool {
	root, err := Root(stateDir, account, profile)
	if err != nil {
		return false
	}
	fi, err := os.Lstat(filepath.Join(root, JobFile))
	return err == nil && fi.Mode().IsRegular()
}

func withJobLock(root string, fn func() error) error {
	ctx, cancel := context.WithTimeout(context.Background(), jobLockWait)
	defer cancel()
	unlock, err := flock.Lock(ctx, filepath.Join(root, JobLockFile))
	if err != nil {
		return fmt.Errorf("lock %s: %w", JobFile, err)
	}
	defer unlock()
	return fn()
}

func UpdateJob(stateDir, account, profile string, fn func(j *Job, found bool) error) (Job, error) {
	root, err := ensureRoot(stateDir, account, profile)
	if err != nil {
		return Job{}, err
	}
	var out Job
	err = withJobLock(root, func() error {
		j, found, err := loadJobAt(root, account, profile)
		if err != nil {
			return err
		}
		gen := j.Generation
		if err := fn(&j, found); err != nil {
			return err
		}
		j.Account, j.Profile = account, profile
		j.Generation = gen + 1
		j.UpdatedAtNS = time.Now().UnixNano()
		if j.FirstGeneration == 0 {
			j.FirstGeneration = j.Generation
			j.QueuedAt = time.Unix(0, j.UpdatedAtNS).UTC()
		}
		out = j
		return writeJob(root, j)
	})
	return out, err
}

func writeJob(root string, j Job) error {
	saved := savedJob{Job: j}
	if Waiting(j.WaitState) {
		saved.NetworkWait, saved.WaitState = j.WaitState, ""
	}
	b, err := json.MarshalIndent(saved, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(filepath.Join(root, JobFile), append(b, '\n'), 0o600)
}

func SetDesired(stateDir, account, profile, state string, match func(Job) bool) (Job, bool, error) {
	if !JobExists(stateDir, account, profile) {
		return Job{}, false, nil
	}
	j, err := UpdateJob(stateDir, account, profile, func(j *Job, found bool) error {
		if !found || j.DesiredState == DesiredIdle || match != nil && !match(*j) {
			return fs.ErrNotExist
		}
		if j.FirstGeneration == 0 {
			j.FirstGeneration = j.Generation
		}
		j.DesiredState = state
		j.Refused = Refusal{Whole: j.Refused.Whole}
		if !Waiting(j.WaitState) {
			j.WaitState = ""
			j.NextAttemptAt = time.Time{}
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return Job{}, false, nil
	}
	return j, err == nil, err
}

func MarkIdleIf(stateDir, account, profile string, generation uint64) (bool, error) {
	return updateCurrent(stateDir, account, profile, generation, func(j *Job) {
		j.DesiredState = DesiredIdle
		j.Refused = Refusal{}
		j.OfflineDeferrals = nil
		j.WaitState = ""
		j.NextAttemptAt = time.Time{}
	})
}

func SetWait(stateDir string, job Job, state string, until time.Time) error {
	_, err := SetRetry(stateDir, job, state, until, "", 0)
	return err
}

func SetRetry(stateDir string, job Job, state string, until time.Time, phase string, deferrals int) (bool, error) {
	return updateCurrent(stateDir, job.Account, job.Profile, job.Generation, func(j *Job) {
		if phase != "" && state == StateOffline {
			if j.OfflineDeferrals == nil {
				j.OfflineDeferrals = make(map[string]int)
			}
			j.OfflineDeferrals[phase] = max(j.OfflineDeferrals[phase], deferrals)
		}
		if Waiting(j.WaitState) && j.NextAttemptAt.After(until) && j.NextAttemptAt.After(time.Now()) {
			return
		}
		j.WaitState, j.NextAttemptAt = state, until.UTC()
		if Waiting(state) {
			j.UpdatedAtNS = time.Now().UnixNano()
		}
	})
}

func SetRefused(stateDir string, job Job, refused Refusal, pause bool) error {
	_, err := updateCurrent(stateDir, job.Account, job.Profile, job.Generation, func(j *Job) {
		j.Refused = refused
		if pause {
			j.DesiredState, j.WaitState, j.NextAttemptAt = DesiredPaused, "", time.Time{}
		}
	})
	return err
}

func ClearOffline(stateDir string, job Job, phase string) error {
	_, err := updateCurrent(stateDir, job.Account, job.Profile, job.Generation, func(j *Job) {
		delete(j.OfflineDeferrals, phase)
	})
	return err
}

func updateCurrent(stateDir, account, profile string, generation uint64, apply func(*Job)) (bool, error) {
	root, err := Root(stateDir, account, profile)
	if err != nil {
		return false, err
	}
	marked := false
	err = withJobLock(root, func() error {
		j, found, err := loadJobAt(root, account, profile)
		if err != nil || !found || j.Generation != generation {
			return err
		}
		apply(&j)
		marked = true
		return writeJob(root, j)
	})
	return marked, err
}

func DiscoverJobs(stateDir string) ([]Job, error) {
	accounts, err := os.ReadDir(filepath.Join(stateDir, Dir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Job
	var errs []error
	for _, a := range accounts {
		account, ok := strings.CutPrefix(a.Name(), "@")
		if !ok || !a.IsDir() || !ValidSegment(account) {
			continue
		}
		profiles, err := os.ReadDir(filepath.Join(stateDir, Dir, a.Name()))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, p := range profiles {
			if !p.IsDir() || !ValidSegment(p.Name()) {
				continue
			}
			j, found, err := LoadJob(stateDir, account, p.Name())
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if found {
				out = append(out, j)
			}
		}
	}
	slices.SortFunc(out, func(a, b Job) int {
		return cmp.Or(cmp.Compare(a.UpdatedAtNS, b.UpdatedAtNS), strings.Compare(a.Account, b.Account), strings.Compare(a.Profile, b.Profile))
	})
	return out, errors.Join(errs...)
}

func DiscoverWantedJobs(stateDir string) ([]Job, error) {
	all, err := DiscoverJobs(stateDir)
	return slices.DeleteFunc(all, func(j Job) bool { return j.DesiredState != DesiredRunning }), err
}
