package update

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const DefaultBase = "https://useyawl.com/releases"

const SumsVersionPrefix = "# yawl "

func SumsHeader(version string) string { return SumsVersionPrefix + version }

var syncFile = (*os.File).Sync

var ErrNoKey = errors.New("This build has no release key, so it cannot update itself. Install a release build.")

type Updater struct {
	Base, Latest string
	Key          ed25519.PublicKey
	HTTP         *http.Client
}

func Default(base string) (Updater, error) {
	k, err := base64.StdEncoding.DecodeString(ReleaseKey)
	if ReleaseKey == "" || err != nil || len(k) != ed25519.PublicKeySize {
		return Updater{}, ErrNoKey
	}
	if base == "" {
		base = DefaultBase
	}
	base = strings.TrimRight(base, "/")
	return Updater{Base: base, Latest: base + "/latest", Key: k}, nil
}

func (u Updater) client() *http.Client {
	if u.HTTP != nil {
		return u.HTTP
	}
	return &http.Client{Timeout: 10 * time.Minute}
}

func (u Updater) get(ctx context.Context, url string, w io.Writer) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	res, err := u.client().Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return res.StatusCode, nil
	}
	_, err = io.Copy(w, io.LimitReader(res.Body, 512<<20))
	return res.StatusCode, err
}

func (u Updater) LatestVersion(ctx context.Context) (string, error) {
	var buf bytes.Buffer
	code, err := u.get(ctx, u.Latest, &buf)
	if err != nil {
		return "", err
	}
	if code != http.StatusOK {
		return "", fmt.Errorf("the release list answered %d", code)
	}
	var out struct {
		Tag string `json:"tag_name"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil || out.Tag == "" {
		return "", errors.New("the release list has no tag")
	}
	return strings.TrimPrefix(out.Tag, "v"), nil
}

func (u Updater) Fetch(ctx context.Context, version, goos, goarch, dir string) (string, error) {
	version = strings.TrimPrefix(version, "v")
	name := "yawl-" + goos + "-" + goarch
	root := u.Base + "/v" + version + "/"
	var sums, sig bytes.Buffer
	if code, err := u.get(ctx, root+"SHA256SUMS", &sums); err != nil {
		return "", err
	} else if code != http.StatusOK {
		return "", fmt.Errorf("Release v%s has no %s.", version, name)
	}
	if code, err := u.get(ctx, root+"SHA256SUMS.sig", &sig); err != nil {
		return "", err
	} else if code == http.StatusNotFound {
		return "", fmt.Errorf("Release v%s has no SHA256SUMS.sig.", version)
	} else if code != http.StatusOK || !ed25519.Verify(u.Key, sums.Bytes(), sig.Bytes()) {
		return "", errors.New("The release signature does not match this build's key.")
	}
	head, _, _ := strings.Cut(sums.String(), "\n")
	named, versioned := strings.CutPrefix(head, SumsVersionPrefix)
	if !versioned {
		return "", errors.New("This release's SHA256SUMS does not name its version; it was made before version binding.")
	}
	if named != version {
		return "", fmt.Errorf("This release's SHA256SUMS names v%s, not v%s.", named, version)
	}
	want := ""
	sc := bufio.NewScanner(&sums)
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) == 2 && f[1] == name {
			want = f[0]
		}
	}
	if want == "" {
		return "", fmt.Errorf("Release v%s has no %s.", version, name)
	}
	f, err := os.CreateTemp(dir, ".yawl-new-*")
	if err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	h := sha256.New()
	code, err := u.get(ctx, root+name, io.MultiWriter(f, h))
	if err != nil {
		return "", err
	}
	if code != http.StatusOK {
		return "", fmt.Errorf("Release v%s has no %s.", version, name)
	}
	if hex.EncodeToString(h.Sum(nil)) != want {
		return "", fmt.Errorf("%s does not match SHA256SUMS.", name)
	}
	if err := f.Chmod(0o755); err != nil {
		return "", err
	}
	if err := syncFile(f); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	ok = true
	return f.Name(), nil
}

// A rename keeps the running process's file whole: it holds the old inode,
// and the next start reads the new one.
func Swap(path, exe string) error { return os.Rename(path, exe) }

func SwapKeepingPrev(path, exe string) error {
	prev := exe + ".prev"
	os.Remove(prev)
	if err := os.Link(exe, prev); err != nil {
		if !linkUnsupported(err) {
			return err
		}
		return swapByRenames(path, exe, prev)
	}
	if err := os.Rename(path, exe); err != nil {
		os.Remove(prev)
		return err
	}
	return nil
}

func swapByRenames(path, exe, prev string) error {
	if err := os.Rename(exe, prev); err != nil {
		return err
	}
	if err := os.Rename(path, exe); err != nil {
		if back := os.Rename(prev, exe); back != nil {
			return errors.Join(err, back)
		}
		return err
	}
	return nil
}

func linkUnsupported(err error) bool {
	return errors.Is(err, syscall.EXDEV) || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOSYS)
}

func SwapBack(exe string) error {
	prev, failed := exe+".prev", exe+".failed"
	if _, err := os.Stat(prev); err != nil {
		return err
	}
	os.Remove(failed)
	if err := os.Link(exe, failed); err != nil {
		if !linkUnsupported(err) {
			return err
		}
		if err := os.Rename(exe, failed); err != nil {
			return err
		}
		if err := os.Rename(prev, exe); err != nil {
			if back := os.Rename(failed, exe); back != nil {
				return errors.Join(err, back)
			}
			return err
		}
		return nil
	}
	if err := os.Rename(prev, exe); err != nil {
		os.Remove(failed)
		return err
	}
	return nil
}

var rename = os.Rename

func SwapWithPrev(exe string) error {
	prev, next := exe+".prev", exe+".next"
	if _, err := os.Stat(prev); err != nil {
		return err
	}
	os.Remove(next)
	if err := os.Link(exe, next); err != nil {
		if !linkUnsupported(err) {
			return err
		}
		if err := rename(exe, next); err != nil {
			return err
		}
	}
	if err := rename(prev, exe); err != nil {
		return errors.Join(err, rename(next, exe))
	}
	if err := rename(next, prev); err != nil {
		if back := os.Link(exe, prev); back != nil {
			return errors.Join(err, back)
		}
		return errors.Join(err, rename(next, exe))
	}
	return nil
}

func Older(a, b string) bool {
	pa, pb := strings.Split(strings.SplitN(a, "-", 2)[0], "."), strings.Split(strings.SplitN(b, "-", 2)[0], ".")
	for i := 0; i < len(pa) && i < len(pb); i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return x < y
		}
	}
	return len(pa) < len(pb)
}

type Stamped struct {
	Version  string
	Protocol int
}

const (
	versionSymbol  = "main.version"
	protocolSymbol = "github.com/behzodhalil/yawl/internal/server/updateguard.Protocol"
)

func Stamp(path string) (Stamped, error) {
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return Stamped{}, err
	}
	for _, s := range info.Settings {
		if s.Key == "-ldflags" {
			return parseLdflags(s.Value), nil
		}
	}
	return Stamped{}, nil
}

func parseLdflags(s string) Stamped {
	var st Stamped
	fields := strings.Fields(s)
	for i, f := range fields {
		f = strings.Trim(f, `'"`)
		var kv string
		switch {
		case f == "-X" && i+1 < len(fields):
			kv = strings.Trim(fields[i+1], `'"`)
		case strings.HasPrefix(f, "-X="):
			kv = strings.TrimPrefix(f, "-X=")
		default:
			continue
		}
		sym, val, _ := strings.Cut(kv, "=")
		switch sym {
		case versionSymbol:
			st.Version = val
		case protocolSymbol:
			st.Protocol, _ = strconv.Atoi(val)
		}
	}
	return st
}
