package updateguard

import (
	"encoding/json"
	"os"
	"path/filepath"
)

const (
	ResultFile = "update-result.json"
	SeenFile   = "update-result.seen.json"
	PrevFile   = "update-prev.json"
	LockFile   = "update-guard.lock"
)

type Prev struct {
	Version string `json:"version"`
}

type Result struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
	Journal string `json:"journal"`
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
