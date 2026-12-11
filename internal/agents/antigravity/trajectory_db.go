package antigravity

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/sqliteread"
)

const (
	antigravityGenMetaMaxBytes      = 16 << 20
	antigravityGenMetaMaxTotalBytes = 32 << 20
	antigravityGenMetaMaxRows       = 4096
	antigravityGenMetaMaxSteps      = 4096
	antigravityGenMetaMaxTotalSteps = 16384
	antigravityMaxStepModels        = 256
	antigravityTrajectoryTimeout    = time.Second
	antigravityTrajectoryRetry      = 2
	antigravityTrajectoryWait       = 20 * time.Millisecond
)

type antigravityTrajectoryModels struct {
	byStep map[int64]string
	latest string
}

func (m antigravityTrajectoryModels) exactForStep(step int64) string {
	if step >= 0 {
		return m.byStep[step]
	}
	return ""
}

func (m antigravityTrajectoryModels) forStep(step int64) string {
	return cmp.Or(m.exactForStep(step), m.latest)
}

func antigravityTrajectoryDBPath(appData, id string) string {
	if appData == "" || id == "" {
		return ""
	}
	return filepath.Join(appData, "conversations", id+".db")
}

func trajectoryDBReady(path string) (bool, error) {
	if path == "" {
		return false, nil
	}
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return false, nil
	}
	return true, nil
}

func readAntigravityTrajectoryModels(ctx context.Context, path string) (antigravityTrajectoryModels, error) {
	ready, err := trajectoryDBReady(path)
	if err != nil || !ready {
		return antigravityTrajectoryModels{}, err
	}
	var out antigravityTrajectoryModels
	err = sqliteread.ReadRetry(ctx, path, antigravityTrajectoryRetry, antigravityTrajectoryWait, func(tx *sql.Tx) error {
		var qerr error
		out, qerr = loadAntigravityTrajectoryModels(ctx, tx)
		return qerr
	})
	if errors.Is(err, fs.ErrNotExist) {
		return antigravityTrajectoryModels{}, nil
	}
	if err != nil {
		return antigravityTrajectoryModels{}, err
	}
	return out, nil
}

func readAntigravityLatestModel(ctx context.Context, path string) (string, error) {
	ready, err := trajectoryDBReady(path)
	if err != nil || !ready {
		return "", err
	}
	var model string
	err = sqliteread.ReadRetry(ctx, path, antigravityTrajectoryRetry, antigravityTrajectoryWait, func(tx *sql.Tx) error {
		var qerr error
		model, qerr = loadAntigravityLatestModel(ctx, tx)
		return qerr
	})
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return model, nil
}

func updateAntigravityTrajectoryModels(ctx context.Context, path string, state *antigravityCallState) error {
	if path == "" {
		return nil
	}
	preKey, exists, err := sqliteread.StatKey(path, true)
	if err != nil || !exists || preKey.Size == 0 {
		return err
	}
	if state.GenMetaFileKey != nil && *state.GenMetaFileKey == preKey {
		return nil
	}
	var (
		nextIdx       = state.GenMetaNextIdx
		steppedLatest string
		anyLatest     string
		delta         map[int64]string
		capped        bool
	)
	err = sqliteread.ReadRetry(ctx, path, antigravityTrajectoryRetry, antigravityTrajectoryWait, func(tx *sql.Tx) error {
		nextIdx = state.GenMetaNextIdx
		steppedLatest = ""
		anyLatest = ""
		delta = nil
		capped = false
		ok, qerr := hasGenMetaColumns(ctx, tx)
		if qerr != nil || !ok {
			return qerr
		}
		rows, qerr := tx.QueryContext(ctx,
			`SELECT idx, CASE WHEN length(CAST(data AS BLOB)) <= ? THEN data END FROM gen_metadata WHERE idx >= ? ORDER BY idx ASC LIMIT ?`,
			antigravityGenMetaMaxBytes, state.GenMetaNextIdx, antigravityGenMetaMaxRows+1)
		if qerr != nil {
			return qerr
		}
		totalBytes := 0
		rowCount := 0
		for rows.Next() {
			rowCount++
			if rowCount > antigravityGenMetaMaxRows {
				capped = true
				break
			}
			var (
				idx  int64
				blob []byte
			)
			if qerr := rows.Scan(&idx, &blob); qerr != nil {
				_ = rows.Close()
				return qerr
			}
			if len(blob) > 0 && totalBytes+len(blob) > antigravityGenMetaMaxTotalBytes {
				capped = true
				break
			}
			nextIdx = idx + 1
			if len(blob) == 0 {
				continue
			}
			totalBytes += len(blob)
			steps, model := parseAntigravityGenMeta(blob)
			if model == "" {
				continue
			}
			anyLatest = model
			if len(steps) > 0 {
				steppedLatest = model
				if delta == nil {
					delta = map[int64]string{}
				}
				for _, step := range steps {
					delta[step] = model
				}
				if len(delta) > antigravityMaxStepModels*2 {
					pruneAntigravityStepModels(delta)
				}
			}
		}
		return sqliteread.CloseRows(rows)
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	state.GenMetaNextIdx = nextIdx
	if len(delta) > 0 {
		if state.StepModels == nil {
			state.StepModels = map[int64]string{}
		}
		maps.Copy(state.StepModels, delta)
		pruneAntigravityStepModels(state.StepModels)
	}
	if steppedLatest != "" {
		state.Model = steppedLatest
	} else if state.Model == "" && anyLatest != "" {
		state.Model = anyLatest
	}
	if !capped {
		if postKey, postExists, postErr := sqliteread.StatKey(path, true); postErr == nil && postExists && postKey == preKey {
			k := preKey
			state.GenMetaFileKey = &k
		} else {
			state.GenMetaFileKey = nil
		}
	} else {
		state.GenMetaFileKey = nil
	}
	return nil
}

func pruneAntigravityStepModels(m map[int64]string) {
	if len(m) <= antigravityMaxStepModels {
		return
	}
	keys := slices.Sorted(maps.Keys(m))
	for _, k := range keys[:len(keys)-antigravityMaxStepModels] {
		delete(m, k)
	}
}

func hasGenMetaColumns(ctx context.Context, tx *sql.Tx) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM pragma_table_info('gen_metadata')`)
	if err != nil {
		return false, err
	}
	cols := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return false, err
		}
		cols[name] = true
	}
	if err := sqliteread.CloseRows(rows); err != nil {
		return false, err
	}
	return cols["idx"] && cols["data"], nil
}

func loadAntigravityLatestModel(ctx context.Context, tx *sql.Tx) (string, error) {
	ok, err := hasGenMetaColumns(ctx, tx)
	if err != nil || !ok {
		return "", err
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT CASE WHEN length(CAST(data AS BLOB)) <= ? THEN data END FROM gen_metadata ORDER BY idx DESC LIMIT ?`,
		antigravityGenMetaMaxBytes, antigravityGenMetaMaxRows)
	if err != nil {
		return "", err
	}
	var (
		anyLatest  string
		totalBytes int
	)
	for rows.Next() {
		var blob []byte
		if err := rows.Scan(&blob); err != nil {
			_ = rows.Close()
			return "", err
		}
		if len(blob) == 0 {
			continue
		}
		if totalBytes+len(blob) > antigravityGenMetaMaxTotalBytes {
			break
		}
		totalBytes += len(blob)
		steps, model := parseAntigravityGenMeta(blob)
		if model == "" {
			continue
		}
		if len(steps) > 0 {
			return model, sqliteread.CloseRows(rows)
		}
		if anyLatest == "" {
			anyLatest = model
		}
	}
	return anyLatest, sqliteread.CloseRows(rows)
}

func loadAntigravityTrajectoryModels(ctx context.Context, tx *sql.Tx) (antigravityTrajectoryModels, error) {
	ok, err := hasGenMetaColumns(ctx, tx)
	if err != nil || !ok {
		return antigravityTrajectoryModels{}, err
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT CASE WHEN length(CAST(data AS BLOB)) <= ? THEN data END FROM gen_metadata ORDER BY idx ASC LIMIT ?`,
		antigravityGenMetaMaxBytes, antigravityGenMetaMaxRows)
	if err != nil {
		return antigravityTrajectoryModels{}, err
	}
	var (
		out        antigravityTrajectoryModels
		anyLatest  string
		totalBytes int
	)
	for rows.Next() {
		var blob []byte
		if err := rows.Scan(&blob); err != nil {
			_ = rows.Close()
			return antigravityTrajectoryModels{}, err
		}
		if len(blob) == 0 {
			continue
		}
		if totalBytes+len(blob) > antigravityGenMetaMaxTotalBytes {
			break
		}
		totalBytes += len(blob)
		steps, model := parseAntigravityGenMeta(blob)
		if model == "" {
			continue
		}
		anyLatest = model
		if len(steps) > 0 {
			out.latest = model
			if out.byStep == nil {
				out.byStep = map[int64]string{}
			}
			for _, step := range steps {
				if _, exists := out.byStep[step]; !exists && len(out.byStep) >= antigravityGenMetaMaxTotalSteps {
					continue
				}
				out.byStep[step] = model
			}
		}
	}
	if out.latest == "" {
		out.latest = anyLatest
	}
	return out, sqliteread.CloseRows(rows)
}
