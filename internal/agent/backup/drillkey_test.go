package backup

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"filippo.io/age"

	"github.com/behzodhalil/yawl/internal/seal"
)

func TestDrillKeyMadeOnceAndPrivate(t *testing.T) {
	dir := t.TempDir()
	a, err := DrillKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := DrillKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	if a.Recipient().String() != b.Recipient().String() {
		t.Fatal("a second call made a new key")
	}
	fi, err := os.Stat(filepath.Join(dir, "drill.key"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
}

func TestFingerprintShortAndStable(t *testing.T) {
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	f := Fingerprint(id.Recipient())
	if len(f) != 16 || f != Fingerprint(id.Recipient()) {
		t.Fatalf("%q", f)
	}
}

func TestEncrypterOpensWithEitherKey(t *testing.T) {
	pub, priv, err := seal.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	rec, err := Identity(priv)
	if err != nil {
		t.Fatal(err)
	}
	drill, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w, err := encrypter(&buf, pub, drill.Recipient())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("dump")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []age.Identity{rec, drill} {
		r, err := age.Decrypt(bytes.NewReader(buf.Bytes()), id)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := io.ReadAll(r); string(got) != "dump" {
			t.Fatalf("%q", got)
		}
	}
}

func TestDrillKeyConcurrentFirstCallsAgree(t *testing.T) {
	dir := t.TempDir()
	const callers = 8
	got := make([]string, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, err := DrillKey(dir)
			if err != nil {
				t.Error(err)
				return
			}
			got[i] = id.Recipient().String()
		}()
	}
	wg.Wait()
	for _, g := range got {
		if g != got[0] {
			t.Fatalf("recipients differ: %v", got)
		}
	}
}
