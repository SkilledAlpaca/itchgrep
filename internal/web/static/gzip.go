package static

import (
	"bytes"
	"compress/gzip"
	"io/fs"
	"path"
)

// gzipped holds a level 9 gzip copy of each embedded text file, made once when
// the process starts, so a request pays no compression CPU and the bytes are
// smaller than the level 5 the middleware gives on the fly. Only files that
// shrink are kept. Images are already compressed and are left out.
var gzipped = mustGzip(FS)

func compressible(name string) bool {
	switch path.Ext(name) {
	case ".css", ".js", ".svg":
		return true
	}
	return false
}

func mustGzip(fsys fs.FS) map[string][]byte {
	out := map[string][]byte{}
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !compressible(p) {
			return err
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		var buf bytes.Buffer
		zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		if err != nil {
			return err
		}
		if _, err := zw.Write(b); err != nil {
			return err
		}
		if err := zw.Close(); err != nil {
			return err
		}
		if buf.Len() < len(b) {
			out[p] = buf.Bytes()
		}
		return nil
	})
	if err != nil {
		panic("static: compressing embedded files: " + err.Error())
	}
	return out
}

// Gzipped returns the level 9 gzip copy of an embedded file, and false when the
// file has none (an image, or a file that does not shrink). The caller must not
// modify the bytes.
func Gzipped(name string) ([]byte, bool) {
	b, ok := gzipped[name]
	return b, ok
}
