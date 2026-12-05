package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/behzodhalil/yawl/internal/agent/runtime"
	"github.com/behzodhalil/yawl/internal/seal"
)

func volumeTar(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, h := range []tar.Header{
		{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "./a.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 5},
		{Name: "./empty", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "./link", Typeflag: tar.TypeSymlink, Linkname: "a.txt"},
		{Name: "./hard", Typeflag: tar.TypeLink, Linkname: "./a.txt"},
	} {
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			w.Write([]byte("hello"))
		}
	}
	w.Close()
	return b.Bytes()
}

func TestTarCountRegularFilesOnly(t *testing.T) {
	c := countTar()
	c.Write(volumeTar(t))
	got := c.Close()
	if got == nil || *got != (TarCount{Files: 2, Bytes: 5}) {
		t.Fatalf("%+v", got)
	}
	if want := map[string]int64{"files": 2, "bytes": 5}; !maps.Equal(got.Rows(), want) {
		t.Fatalf("%v", got.Rows())
	}
}

func TestTarCountNotATarNeverBlocks(t *testing.T) {
	junk := make([]byte, 1<<20)
	rand.Read(junk)
	done := make(chan *TarCount, 1)
	go func() {
		c := countTar()
		c.Write(junk)
		c.Write(junk)
		done <- c.Close()
	}()
	select {
	case got := <-done:
		if got != nil {
			t.Fatalf("%+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the counter blocked the writer")
	}
}

func TestTarCountCutShortIsNoCount(t *testing.T) {
	c := countTar()
	whole := volumeTar(t)
	c.Write(whole[:700])
	if got := c.Close(); got != nil {
		t.Fatalf("%+v", got)
	}
}

func TestDumpVolumeCountedCountsWhatItUploads(t *testing.T) {
	tarball := volumeTar(t)
	rt := &runtime.Fake{OnRun: func(runtime.ContainerSpec, []byte) (string, int, string, error) { return string(tarball), 0, "", nil }}
	pub, _, _ := seal.GenerateKey()
	size, sum, count, err := DumpVolumeCounted(context.Background(), rt, "yawl-acme-production-web-uploads", pub, storing(t), "k")
	if err != nil || size == 0 || sum == "" {
		t.Fatalf("%d %q %v", size, sum, err)
	}
	if count == nil || *count != (TarCount{Files: 2, Bytes: 5}) {
		t.Fatalf("%+v", count)
	}
	if len(rt.Ran) != 1 || rt.Ran[0].Spec.Cmd[0] != "tar" {
		t.Fatalf("%+v", rt.Ran)
	}
}

func TestDrillTarCountsTheStream(t *testing.T) {
	tarball := volumeTar(t)
	enc, id := encrypted(t, tarball)
	rt := &runtime.Fake{OnRun: func(_ runtime.ContainerSpec, stdin []byte) (string, int, string, error) {
		if !bytes.Equal(stdin, tarball) {
			return "", 1, "stdin differs", nil
		}
		return "", 0, "", nil
	}}
	rows, err := drillTarStream(context.Background(), rt, runtime.ContainerSpec{Cmd: []string{"sh"}}, bytes.NewReader(enc.Bytes()), id, sumOf(enc.Bytes()))
	if err != nil || !maps.Equal(rows, map[string]int64{"files": 2, "bytes": 5}) {
		t.Fatalf("rows %v err %v", rows, err)
	}
}

type stdinLeftReading struct {
	*runtime.Fake
	done chan struct{}
}

func (s *stdinLeftReading) RunOnce(_ context.Context, _ runtime.ContainerSpec, stdin io.Reader, _ io.Writer) (int, string, error) {
	one := make([]byte, 1)
	stdin.Read(one)
	go func() {
		defer close(s.done)
		for {
			if _, err := stdin.Read(one); err != nil {
				return
			}
			goruntime.Gosched()
		}
	}()
	return 0, "", nil
}

func TestDrillTarStdinStillReadingAfterExit(t *testing.T) {
	tarball := volumeTar(t)
	enc, id := encrypted(t, tarball)
	for range 20 {
		rt := &stdinLeftReading{Fake: &runtime.Fake{}, done: make(chan struct{})}
		rows, err := drillTarStream(context.Background(), rt, runtime.ContainerSpec{Cmd: []string{"sh"}}, bytes.NewReader(enc.Bytes()), id, sumOf(enc.Bytes()))
		<-rt.done
		if err != nil || !maps.Equal(rows, map[string]int64{"files": 2, "bytes": 5}) {
			t.Fatalf("rows %v err %v", rows, err)
		}
	}
}

func TestDrillTarRefusesWhatIsNotATar(t *testing.T) {
	enc, id := encrypted(t, []byte("not a tar at all, just words"))
	rt := &runtime.Fake{}
	_, err := drillTarStream(context.Background(), rt, runtime.ContainerSpec{Cmd: []string{"sh"}}, bytes.NewReader(enc.Bytes()), id, sumOf(enc.Bytes()))
	if err == nil || !strings.Contains(err.Error(), "not a whole tar") {
		t.Fatalf("err %v", err)
	}
}

func TestDrillTarChangedInStorage(t *testing.T) {
	enc, id := encrypted(t, volumeTar(t))
	rt := &runtime.Fake{}
	_, err := drillTarStream(context.Background(), rt, runtime.ContainerSpec{Cmd: []string{"sh"}}, bytes.NewReader(enc.Bytes()), id, sumOf([]byte("x")))
	if err == nil || !strings.Contains(err.Error(), "changed in storage") || len(rt.Ran) != 0 {
		t.Fatalf("err %v ran %d", err, len(rt.Ran))
	}
}

func storing(t *testing.T) Target {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		q := r.URL.Query()
		switch {
		case r.Method == "POST" && q.Has("uploads"):
			io.WriteString(w, `<InitiateMultipartUploadResult><Bucket>b</Bucket><Key>k</Key><UploadId>u1</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == "PUT":
			w.Header().Set("ETag", `"e1"`)
		case r.Method == "POST" && q.Has("uploadId"):
			io.WriteString(w, `<CompleteMultipartUploadResult><Bucket>b</Bucket><Key>k</Key><ETag>"e"</ETag></CompleteMultipartUploadResult>`)
		}
	}))
	t.Cleanup(srv.Close)
	return Target{Endpoint: strings.TrimPrefix(srv.URL, "http://"), Bucket: "backups", Region: "us-east-1", AccessKey: "ak", SecretKey: "sk", Insecure: true}
}
