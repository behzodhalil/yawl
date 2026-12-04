package updateguard

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	ResultFile = "update-result.json"
	SeenFile   = "update-result.seen.json"
	PrevFile   = "update-prev.json"
	LockFile   = "update-guard.lock"
)

const LockStaleAfter = 10 * time.Minute

type Prev struct {
	Version string `json:"version"`
}

type Result struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
	At      int64  `json:"at"`
}

func ReadPrev(data string) (Prev, error) {
	var p Prev
	err := readJSON(filepath.Join(data, PrevFile), &p)
	return p, err
}

func WritePrev(data string, p Prev) error { return writeJSON(filepath.Join(data, PrevFile), p) }

func ReadResult(path string) (Result, error) {
	var r Result
	err := readJSON(path, &r)
	return r, err
}

func WriteResult(data string, r Result) error { return writeJSON(filepath.Join(data, ResultFile), r) }

func rewriteResult(data string, r Result) (taken bool, err error) {
	f, err := os.OpenFile(filepath.Join(data, ResultFile), os.O_WRONLY, 0)
	if os.IsNotExist(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	b, err := json.Marshal(r)
	if err == nil {
		_, err = f.WriteAt(b, 0)
	}
	if err == nil {
		err = f.Truncate(int64(len(b)))
	}
	return false, errors.Join(err, f.Close())
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func WriteLock(data string, now time.Time) error {
	return os.WriteFile(filepath.Join(data, LockFile), []byte(strconv.FormatInt(now.UnixMilli(), 10)), 0o600)
}

func Checking(data string, now time.Time) bool {
	b, err := os.ReadFile(filepath.Join(data, LockFile))
	if err != nil {
		return false
	}
	ms, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	age := now.Sub(time.UnixMilli(ms))
	return err == nil && age < LockStaleAfter && age > -LockStaleAfter
}
