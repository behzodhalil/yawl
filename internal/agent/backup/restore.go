package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"filippo.io/age"
	"github.com/minio/minio-go/v7"

	"github.com/behzodhalil/yawl/internal/agent/runtime"
)

func Restore(ctx context.Context, rt runtime.Runtime, db DB, id *age.X25519Identity, t Target, key, sum, rolesSum string) error {
	if rolesSum == "" {
		return restoreWith(ctx, rt, restoreSpec(db), id, t, key, sum, nil)
	}
	script, err := rolesFrom(ctx, t, key, rolesSum, id, restoreWording)
	if err != nil {
		return err
	}
	return restoreWith(ctx, rt, rolesRestoreSpec(db), id, t, key, sum, rolesHead(script))
}

var SpoolDir string

type wording struct{ decrypt, aborted string }

var (
	restoreWording = wording{decrypt: "decrypt (is it the right recovery key?)", aborted: "; nothing was restored"}
	drillWording   = wording{decrypt: "decrypt with this server's drill key failed"}
)

// age proves no sender: anyone who can write the bucket can encrypt to the public recovery key
func verified(r io.Reader, sum, aborted string) (*os.File, error) {
	if sum == "" {
		return nil, errors.New("no SHA-256 was recorded for it, so it cannot be checked" + aborted)
	}
	if SpoolDir != "" {
		if err := os.MkdirAll(SpoolDir, 0o700); err != nil {
			return nil, err
		}
	}
	f, err := os.CreateTemp(SpoolDir, "restore-*")
	if err != nil {
		return nil, err
	}
	os.Remove(f.Name())
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, h), r); err != nil {
		f.Close()
		return nil, fmt.Errorf("download: %w", err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		f.Close()
		return nil, fmt.Errorf("its SHA-256 is %s, not %s as recorded at backup: it was changed in storage%s", got, sum, aborted)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func restoreSpec(db DB) runtime.ContainerSpec {
	return runtime.ContainerSpec{Image: db.Image, Network: db.Network, Env: []string{"PGPASSWORD=" + db.Password},
		Cmd: []string{"pg_restore", "--no-owner", "--no-privileges", "--exit-on-error", "--single-transaction", "-h", db.Host, "-U", "app", "-d", "app"}}
}

func volumeHelper(volume, script string) runtime.ContainerSpec {
	return runtime.ContainerSpec{Image: "alpine:3", Mounts: []runtime.Mount{{Source: volume, Target: "/data", Volume: true}},
		Cmd: []string{"sh", "-c", script}, Labels: map[string]string{"yawl.backup": "1"}}
}

func VolumeStageSpec(volume string) runtime.ContainerSpec {
	return volumeHelper(volume, "rm -rf /data/.yawl-restore && mkdir /data/.yawl-restore && tar -C /data/.yawl-restore -xf -")
}

func volumeSwapSpec(volume string) runtime.ContainerSpec {
	return volumeHelper(volume, "find /data -mindepth 1 -maxdepth 1 ! -name .yawl-restore -exec rm -rf {} + && "+
		"find /data/.yawl-restore -mindepth 1 -maxdepth 1 -exec mv {} /data/ \\; && rmdir /data/.yawl-restore")
}

func RestoreVolume(ctx context.Context, rt runtime.Runtime, volume string, id *age.X25519Identity, t Target, key, sum string) error {
	c, err := t.client()
	if err != nil {
		return err
	}
	obj, err := c.GetObject(ctx, t.Bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return fmt.Errorf("fetch %s: %w", key, err)
	}
	defer obj.Close()
	if err := restoreVolumeStream(ctx, rt, volume, obj, id, sum); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	return nil
}

func restoreVolumeStream(ctx context.Context, rt runtime.Runtime, volume string, r io.Reader, id *age.X25519Identity, sum string) error {
	f, err := verified(r, sum, restoreWording.aborted)
	if err != nil {
		return err
	}
	defer f.Close()
	plain, err := age.Decrypt(f, id)
	if err != nil {
		return fmt.Errorf("%s: %w", restoreWording.decrypt, err)
	}
	in := &firstErr{r: plain}
	err = run(ctx, rt, VolumeStageSpec(volume), in)
	if _, derr := io.Copy(io.Discard, in); err == nil && derr != nil {
		err = derr
	}
	if err == nil {
		err = in.err
	}
	if err != nil {
		run(context.WithoutCancel(ctx), rt, volumeHelper(volume, "rm -rf /data/.yawl-restore"), nil)
		return fmt.Errorf("the backup did not read whole, the volume is unchanged: %w", err)
	}
	return run(ctx, rt, volumeSwapSpec(volume), nil)
}

// a container reading stdin may swallow a read error
type firstErr struct {
	r   io.Reader
	err error
}

func (f *firstErr) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err != nil && err != io.EOF && f.err == nil {
		f.err = err
	}
	return n, err
}

type handoff struct {
	mu    sync.Mutex
	r     io.Reader
	taken bool
}

func (h *handoff) Read(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.taken {
		return 0, io.EOF
	}
	return h.r.Read(p)
}

func (h *handoff) take() {
	h.mu.Lock()
	h.taken = true
	h.mu.Unlock()
}

func run(ctx context.Context, rt runtime.Runtime, spec runtime.ContainerSpec, stdin io.Reader) error {
	exit, stderr, err := rt.RunOnce(ctx, spec, stdin, nil)
	if err == nil && exit != 0 {
		err = fmt.Errorf("%s exited %d: %s", spec.Cmd[0], exit, stderr)
	}
	return err
}

func RestoreSpec(ctx context.Context, rt runtime.Runtime, spec runtime.ContainerSpec, id *age.X25519Identity, t Target, key, sum string) error {
	return restoreWith(ctx, rt, spec, id, t, key, sum, nil)
}

// busybox tar stops at the first archive's end and has no --ignore-zeros
func RestoreTarsMany(ctx context.Context, rt runtime.Runtime, spec runtime.ContainerSpec, id *age.X25519Identity, t Target, keys, sums []string) error {
	if len(sums) != len(keys) {
		return errors.New("the server sent no SHA-256 for some WAL batches; update the server")
	}
	c, err := t.client()
	if err != nil {
		return err
	}
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() {
		tw := tar.NewWriter(pw)
		for i, key := range keys {
			if err := copyTarGz(ctx, c, t.Bucket, key, sums[i], id, tw); err != nil {
				pw.CloseWithError(fmt.Errorf("%s: %w", key, err))
				return
			}
		}
		pw.CloseWithError(tw.Close())
	}()
	in := &firstErr{r: pr}
	exit, stderr, err := rt.RunOnce(ctx, spec, in, nil)
	if err == nil && in.err != nil {
		err = fmt.Errorf("reading the backup: %w", in.err)
	}
	if err == nil && exit != 0 {
		err = fmt.Errorf("%s exited %d: %s", spec.Cmd[0], exit, stderr)
	}
	return err
}

func copyTarGz(ctx context.Context, c *minio.Client, bucket, key, sum string, id *age.X25519Identity, tw *tar.Writer) error {
	obj, err := c.GetObject(ctx, bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return err
	}
	defer obj.Close()
	f, err := verified(obj, sum, restoreWording.aborted)
	if err != nil {
		return err
	}
	defer f.Close()
	plain, err := age.Decrypt(f, id)
	if err != nil {
		return err
	}
	gz, err := gzip.NewReader(plain)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.Copy(tw, tr); err != nil {
			return err
		}
	}
}

func restoreWith(ctx context.Context, rt runtime.Runtime, spec runtime.ContainerSpec, id *age.X25519Identity, t Target, key, sum string, head []byte) error {
	c, err := t.client()
	if err != nil {
		return err
	}
	obj, err := c.GetObject(ctx, t.Bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return fmt.Errorf("fetch %s: %w", key, err)
	}
	defer obj.Close()
	err = restoreStreamTo(ctx, rt, spec, obj, id, sum, head, nil, nil, restoreWording)
	if err != nil && !errors.Is(err, errRolesApply) {
		return fmt.Errorf("%s: %w", key, err)
	}
	return err
}

func restoreStream(ctx context.Context, rt runtime.Runtime, spec runtime.ContainerSpec, r io.Reader, id *age.X25519Identity, sum string) error {
	return restoreStreamTo(ctx, rt, spec, r, id, sum, nil, nil, nil, restoreWording)
}

func restoreStreamTo(ctx context.Context, rt runtime.Runtime, spec runtime.ContainerSpec, r io.Reader, id *age.X25519Identity, sum string, head []byte, stdout, tap io.Writer, words wording) error {
	f, err := verified(r, sum, words.aborted)
	if err != nil {
		return err
	}
	defer f.Close()
	plain, err := age.Decrypt(f, id)
	if err != nil {
		return fmt.Errorf("%s: %w", words.decrypt, err)
	}
	if tap != nil {
		plain = io.TeeReader(plain, tap)
	}
	if head != nil {
		plain = io.MultiReader(bytes.NewReader(head), plain)
	}
	in := &firstErr{r: plain} // a cut backup must fail: plain SQL can end cleanly at any statement
	stdin := &handoff{r: in}
	exit, stderr, err := rt.RunOnce(ctx, spec, stdin, stdout)
	stdin.take()
	if tap != nil && err == nil && exit == 0 {
		_, err = io.Copy(io.Discard, in)
	}
	if err == nil && in.err != nil {
		err = fmt.Errorf("reading the backup: %w", in.err)
	}
	if err == nil && head != nil && exit == rolesApplyExit {
		err = fmt.Errorf("%w: %s", errRolesApply, strings.TrimSpace(stderr))
	}
	if err == nil && exit != 0 {
		err = fmt.Errorf("%s exited %d: %s", spec.Cmd[0], exit, stderr)
	}
	return err
}
