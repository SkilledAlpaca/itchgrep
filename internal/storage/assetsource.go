package storage

import (
	"fmt"
	"io"
	"os"

	"itchgrep/internal/spool"
	"itchgrep/pkg/models"
)

// AssetSource is a list of listings that can be read more than once, in order,
// one listing at a time, and by position. It is what a publish works from, so
// that the list does not have to be in memory: the slice form (SliceSource) is
// for tests and small callers, and AssetFile, a file in the data directory's
// temporary folder, is what the dataservice's publishes use.
//
// The listing passed to fn, or filled by At, is the caller's to change and is
// not kept by the source. A source is not safe for concurrent use.
type AssetSource interface {
	Len() int
	// Each calls fn for every listing in order, with its position.
	Each(fn func(i int, a *models.Asset) error) error
	// At reads the listing at position i.
	At(i int, a *models.Asset) error
}

// SliceSource is an AssetSource over a slice that is already in memory.
type SliceSource []models.Asset

// Len implements AssetSource.
func (s SliceSource) Len() int { return len(s) }

// Each implements AssetSource. Each listing is a copy, so what fn does to it
// does not reach the slice.
func (s SliceSource) Each(fn func(i int, a *models.Asset) error) error {
	for i := range s {
		a := s[i]
		if err := fn(i, &a); err != nil {
			return err
		}
	}
	return nil
}

// At implements AssetSource.
func (s SliceSource) At(i int, a *models.Asset) error {
	if i < 0 || i >= len(s) {
		return fmt.Errorf("storage: listing %d is outside the %d listings", i, len(s))
	}
	*a = s[i]
	return nil
}

// AssetFile is a finished spool file of listings: a record each, in the order
// they were added, with the offset of every record in memory (8 bytes a
// listing) so that a listing can be read by position.
type AssetFile struct {
	f    *os.File
	path string
	off  []uint64 // off[i] is where record i starts; off[len] is the end
	buf  []byte
}

// Len implements AssetSource.
func (f *AssetFile) Len() int { return len(f.off) - 1 }

// Size is the size of the file in bytes.
func (f *AssetFile) Size() int64 { return int64(f.off[len(f.off)-1]) }

// Path is where the file is.
func (f *AssetFile) Path() string { return f.path }

// Each implements AssetSource: a sequential read of the whole file.
func (f *AssetFile) Each(fn func(i int, a *models.Asset) error) error {
	r := spool.NewRecordReader(io.NewSectionReader(f.f, 0, f.Size()), 1<<20)
	var a models.Asset
	for i := 0; i < f.Len(); i++ {
		b, err := r.Next()
		if err != nil {
			return fmt.Errorf("storage: reading %s: %w", f.path, err)
		}
		if err := decodeAsset(b, &a); err != nil {
			return fmt.Errorf("storage: reading listing %d of %s: %w", i, f.path, err)
		}
		if err := fn(i, &a); err != nil {
			return err
		}
	}
	return nil
}

// At implements AssetSource.
func (f *AssetFile) At(i int, a *models.Asset) error {
	if i < 0 || i >= f.Len() {
		return fmt.Errorf("storage: listing %d is outside the %d listings", i, f.Len())
	}
	n := int(f.off[i+1] - f.off[i])
	if cap(f.buf) < n {
		f.buf = make([]byte, n)
	}
	b := f.buf[:n]
	if _, err := f.f.ReadAt(b, int64(f.off[i])); err != nil {
		return fmt.Errorf("storage: reading listing %d of %s: %w", i, f.path, err)
	}
	payload, err := spool.ParseRecord(b)
	if err != nil {
		return fmt.Errorf("storage: listing %d of %s: %w", i, f.path, err)
	}
	if err := decodeAsset(payload, a); err != nil {
		return fmt.Errorf("storage: reading listing %d of %s: %w", i, f.path, err)
	}
	return nil
}

// Close closes the file. The file itself goes with the run's folder.
func (f *AssetFile) Close() error { return f.f.Close() }

// AssetFileWriter writes an AssetFile.
type AssetFileWriter struct {
	path string
	f    *spool.File
	off  []uint64
	buf  []byte
}

// NewAssetFileWriter starts a spool file at path, which must not exist.
func NewAssetFileWriter(path string) (*AssetFileWriter, error) {
	f, err := spool.Create(path)
	if err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}
	return &AssetFileWriter{path: path, f: f, off: make([]uint64, 1, 1024)}, nil
}

// Len is how many listings have been added.
func (w *AssetFileWriter) Len() int { return len(w.off) - 1 }

// Bytes is how many bytes have been written.
func (w *AssetFileWriter) Bytes() int64 { return int64(w.off[len(w.off)-1]) }

// Add appends a listing.
func (w *AssetFileWriter) Add(a *models.Asset) error {
	w.buf = encodeAsset(w.buf[:0], a)
	if err := spool.WriteRecord(w.f, w.buf); err != nil {
		return fmt.Errorf("storage: writing %s: %w", w.path, err)
	}
	w.off = append(w.off, uint64(w.f.Written()))
	return nil
}

// Finish syncs and closes the file and opens it for reading.
func (w *AssetFileWriter) Finish() (*AssetFile, error) {
	if err := w.f.Close(); err != nil {
		os.Remove(w.path)
		return nil, fmt.Errorf("storage: writing %s: %w", w.path, err)
	}
	f, err := os.Open(w.path)
	if err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}
	return &AssetFile{f: f, path: w.path, off: w.off}, nil
}

// Abort closes the file without keeping it.
func (w *AssetFileWriter) Abort() {
	w.f.Abort()
	os.Remove(w.path)
}

// preparedSource is an AssetSource whose listings are as PutAssets writes them:
// each game has its genre among its tags and the page readings merged in.
type preparedSource struct {
	src AssetSource
	m   *models.GameTagMerger
}

// Prepare returns src with the preparation that PutAssets and BuildIndex apply
// to a list before they write it (the genre as a tag, then the games' page
// readings, models.MergeGameTags), done to each listing as it is read. The
// counts the readings need take one pass over src, made here, and only when
// there are readings.
func Prepare(src AssetSource) (AssetSource, error) {
	f := GetGameTags()
	p := &preparedSource{src: src, m: models.NewGameTagMerger(f, GamesVocabulary())}
	if p.m != nil {
		err := src.Each(func(_ int, a *models.Asset) error {
			p.m.Count(a)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (p *preparedSource) prepare(a *models.Asset) {
	*a = a.WithGenreTag()
	if p.m != nil {
		p.m.Apply(a)
	}
}

func (p *preparedSource) Len() int { return p.src.Len() }

func (p *preparedSource) Each(fn func(i int, a *models.Asset) error) error {
	return p.src.Each(func(i int, a *models.Asset) error {
		p.prepare(a)
		return fn(i, a)
	})
}

func (p *preparedSource) At(i int, a *models.Asset) error {
	if err := p.src.At(i, a); err != nil {
		return err
	}
	p.prepare(a)
	return nil
}
