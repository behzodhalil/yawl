package wg

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

func LoadOrCreateKey(dir string) (wgtypes.Key, error) {
	p := filepath.Join(dir, "wg.key")
	if b, err := os.ReadFile(p); err == nil {
		return wgtypes.ParseKey(strings.TrimSpace(string(b)))
	} else if !errors.Is(err, os.ErrNotExist) {
		return wgtypes.Key{}, err
	}
	k, err := wgtypes.GeneratePrivateKey()
	if err != nil {
		return wgtypes.Key{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return wgtypes.Key{}, err
	}
	return k, os.WriteFile(p, []byte(k.String()+"\n"), 0o600)
}

// Linux refuses a bind to an address no interface has yet without ip_nonlocal_bind
func AllowNonlocalBind(path string) error {
	return os.WriteFile(path, []byte("1\n"), 0o644)
}
