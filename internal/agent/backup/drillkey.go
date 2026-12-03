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
	raw, err := os.ReadFile(path)
	if err == nil {
		return age.ParseX25519Identity(strings.TrimSpace(string(raw)))
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	id, err := age.GenerateX25519Identity()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(id.String()+"\n"), 0o600); err != nil {
		return nil, err
	}
	return id, nil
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
