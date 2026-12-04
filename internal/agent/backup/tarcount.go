package backup

import (
	"archive/tar"
	"io"
)

type TarCount struct{ Files, Bytes int64 }

func (c TarCount) Rows() map[string]int64 {
	return map[string]int64{"files": c.Files, "bytes": c.Bytes}
}

type tarCounter struct {
	w    *io.PipeWriter
	done chan *TarCount
}

func countTar() *tarCounter {
	pr, pw := io.Pipe()
	c := &tarCounter{w: pw, done: make(chan *TarCount, 1)}
	go func() {
		n, err := tally(pr)
		io.Copy(io.Discard, pr)
		if err != nil {
			c.done <- nil
			return
		}
		c.done <- &n
	}()
	return c
}

func (c *tarCounter) Write(p []byte) (int, error) { return c.w.Write(p) }

func (c *tarCounter) Close() *TarCount {
	c.w.Close()
	return <-c.done
}

func tally(r io.Reader) (TarCount, error) {
	var n TarCount
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		if h.Typeflag == tar.TypeReg {
			n.Files++
			n.Bytes += h.Size
		}
	}
}
