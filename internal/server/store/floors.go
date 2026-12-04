package store

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/pressly/goose/v3"

	"github.com/behzodhalil/yawl/internal/update"
)

type rollbackFloor struct {
	Migration   int64
	Since       string
	NoOlderThan string
}

var rollbackFloors []rollbackFloor

const floorFileName = "update-floor.json"

var destructiveUp = regexp.MustCompile(`(?i)\bdrop\s+(table|column)\b|\brename\b`)

func FloorFile(dataDir string) string { return filepath.Join(dataDir, floorFileName) }

func declaresFloor(migration int64) bool {
	for _, f := range rollbackFloors {
		if f.Migration == migration {
			return true
		}
	}
	return false
}

func destructiveUps(fsys fs.FS) ([]int64, error) {
	files, err := fs.Glob(fsys, "migrations/*.sql")
	if err != nil {
		return nil, err
	}
	var out []int64
	for _, name := range files {
		b, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, err
		}
		up := string(b)
		if i := strings.Index(strings.ToLower(up), "-- +goose down"); i >= 0 {
			up = up[:i]
		}
		if !destructiveUp.MatchString(up) {
			continue
		}
		n, err := strconv.ParseInt(strings.SplitN(filepath.Base(name), "_", 2)[0], 10, 64)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

func (s *Store) Floor(ctx context.Context, current string) (string, error) {
	version, err := goose.GetDBVersionContext(ctx, s.DB)
	if err != nil {
		return "", err
	}
	floor := ""
	for _, f := range rollbackFloors {
		applied := f.Migration <= version
		released := f.Since != "" && !update.Older(current, f.Since)
		if (applied || released) && (floor == "" || update.Older(floor, f.NoOlderThan)) {
			floor = f.NoOlderThan
		}
	}
	return floor, nil
}

func writeFloorIfPending(dir string, pending []int64) error {
	floor := ""
	for _, f := range rollbackFloors {
		for _, n := range pending {
			if n == f.Migration && (floor == "" || update.Older(floor, f.NoOlderThan)) {
				floor = f.NoOlderThan
			}
		}
	}
	if floor == "" {
		return nil
	}
	var existing floorFile
	if b, err := os.ReadFile(FloorFile(dir)); err == nil && json.Unmarshal(b, &existing) == nil &&
		existing.Floor != "" && update.Older(floor, existing.Floor) {
		floor = existing.Floor
	}
	b, err := json.Marshal(floorFile{floor})
	if err != nil {
		return err
	}
	tmp := FloorFile(dir) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, FloorFile(dir))
}

type floorFile struct {
	Floor string `json:"floor"`
}
