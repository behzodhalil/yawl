package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"filippo.io/age"

	"github.com/behzodhalil/yawl/internal/seal"
)

const (
	drillKeyFile         = "drill.key"
	fingerprintHexLength = 16
)

func DrillKey(dir string) (*age.X25519Identity, error) {
	path := filepath.Join(dir, drillKeyFile)
	id, err := readDrillKey(path)
	if !errors.Is(err, fs.ErrNotExist) {
		return id, err
	}
	fresh, err := age.GenerateX25519Identity()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(dir, drillKeyFile+".tmp-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(fresh.String() + "\n"); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	err = os.Link(tmp.Name(), path)
	if errors.Is(err, fs.ErrExist) {
		return readDrillKey(path)
	}
	if err != nil {
		return nil, err
	}
	return fresh, nil
}

func readDrillKey(path string) (*age.X25519Identity, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return age.ParseX25519Identity(strings.TrimSpace(string(raw)))
}

func Fingerprint(r *age.X25519Recipient) string {
	sum := sha256.Sum256([]byte(r.String()))
	return hex.EncodeToString(sum[:])[:fingerprintHexLength]
}

func encrypter(w io.Writer, to seal.PublicKey, extra ...age.Recipient) (io.WriteCloser, error) {
	r, err := Recipient(to)
	if err != nil {
		return nil, err
	}
	return age.Encrypt(w, append([]age.Recipient{r}, extra...)...)
}
