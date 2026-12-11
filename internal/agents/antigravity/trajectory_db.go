package antigravity

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/sqliteread"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

const (
	antigravityGenMetaMaxBytes   = 16 << 20
	antigravityTrajectoryTimeout = time.Second
	antigravityTrajectoryRetry   = 2
	antigravityTrajectoryWait    = 20 * time.Millisecond

	genMetaModelInfoField    protowire.Number = 1
	genMetaStepIndicesField  protowire.Number = 2
	genMetaBaseModelField    protowire.Number = 19
	genMetaModelVariantField protowire.Number = 21
)

type antigravityTrajectoryModels struct {
	byStep map[int64]string
	latest string
}

func (m antigravityTrajectoryModels) forStep(step int64) string {
	if step >= 0 {
		if model := m.byStep[step]; model != "" {
			return model
		}
	}
	return m.latest
}

func antigravityTrajectoryDBPath(appData, id string) string {
	if appData == "" || id == "" {
		return ""
	}
	return filepath.Join(appData, "conversations", id+".db")
}

func readAntigravityTrajectoryModels(ctx context.Context, path string) (antigravityTrajectoryModels, error) {
	if path == "" {
		return antigravityTrajectoryModels{}, nil
	}
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return antigravityTrajectoryModels{}, nil
		}
		return antigravityTrajectoryModels{}, err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return antigravityTrajectoryModels{}, nil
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

func loadAntigravityTrajectoryModels(ctx context.Context, tx *sql.Tx) (antigravityTrajectoryModels, error) {
	var table string
	err := tx.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'gen_metadata'`).Scan(&table)
	if errors.Is(err, sql.ErrNoRows) {
		return antigravityTrajectoryModels{}, nil
	}
	if err != nil {
		return antigravityTrajectoryModels{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT CASE WHEN length(data) <= ? THEN data END FROM gen_metadata ORDER BY idx ASC`, antigravityGenMetaMaxBytes)
	if err != nil {
		return antigravityTrajectoryModels{}, err
	}
	var (
		out       antigravityTrajectoryModels
		anyLatest string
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
				out.byStep[step] = model
			}
		}
	}
	if out.latest == "" {
		out.latest = anyLatest
	}
	return out, sqliteread.CloseRows(rows)
}

func parseAntigravityGenMeta(b []byte) (steps []int64, model string) {
	var baseModel, variantModel string
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return steps, cmp.Or(variantModel, baseModel)
		}
		b = b[n:]
		switch {
		case num == genMetaModelInfoField && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return steps, cmp.Or(variantModel, baseModel)
			}
			base, variant := parseAntigravityGenMetaInner(v)
			baseModel = cmp.Or(base, baseModel)
			variantModel = cmp.Or(variant, variantModel)
			b = b[m:]
		case num == genMetaStepIndicesField && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return steps, cmp.Or(variantModel, baseModel)
			}
			for len(v) > 0 {
				step, k := protowire.ConsumeVarint(v)
				if k < 0 {
					break
				}
				steps = append(steps, int64(step))
				v = v[k:]
			}
			b = b[m:]
		case num == genMetaStepIndicesField && typ == protowire.VarintType:
			step, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return steps, cmp.Or(variantModel, baseModel)
			}
			steps = append(steps, int64(step))
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return steps, cmp.Or(variantModel, baseModel)
			}
			b = b[m:]
		}
	}
	return steps, cmp.Or(variantModel, baseModel)
}

func parseAntigravityGenMetaInner(b []byte) (base, variant string) {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return base, variant
		}
		b = b[n:]
		switch {
		case (num == genMetaBaseModelField || num == genMetaModelVariantField) && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return base, variant
			}
			if s := cleanAntigravityModel(v); s != "" {
				if num == genMetaModelVariantField {
					variant = s
				} else {
					base = s
				}
			}
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return base, variant
			}
			b = b[m:]
		}
	}
	return base, variant
}

func cleanAntigravityModel(v []byte) string {
	if !utf8.Valid(v) {
		return ""
	}
	s := strings.TrimSpace(string(v))
	if !hookrun.ShortLabel(s) {
		return ""
	}
	return s
}
