package storage

import (
	"encoding/binary"
	"errors"
	"fmt"

	"itchgrep/pkg/models"
)

// The spool files hold listings in a compact binary form, not JSON: it keeps the
// exact bytes of every string (JSON would turn invalid UTF-8 into U+FFFD, and
// the index and the title order would then see other text than a publish that
// held the list in memory), it tells a nil tag list from an empty one, and it is
// cheaper to read than JSON. A test sets every field of models.Asset by
// reflection and checks that it comes back, so a field added to the model and
// forgotten here fails the build's tests.

// EncodeAsset appends the compact encoding of a to b, for a spool file or a sort
// that holds listings.
func EncodeAsset(b []byte, a *models.Asset) []byte { return encodeAsset(b, a) }

// DecodeAsset reads what EncodeAsset wrote into a, which it overwrites.
func DecodeAsset(b []byte, a *models.Asset) error { return decodeAsset(b, a) }

// encodeAsset appends the encoding of a to b.
func encodeAsset(b []byte, a *models.Asset) []byte {
	b = appendString(b, a.GameId)
	b = appendString(b, a.Title)
	b = appendString(b, a.Author)
	b = appendString(b, a.Description)
	b = appendString(b, a.Link)
	b = appendString(b, a.ThumbUrl)
	if a.Tags == nil {
		b = binary.AppendUvarint(b, 0)
	} else {
		b = binary.AppendUvarint(b, uint64(len(a.Tags))+1)
		for _, t := range a.Tags {
			b = appendString(b, t)
		}
	}
	b = appendString(b, a.Price)
	if a.PayWhatYouWant {
		b = append(b, 1)
	} else {
		b = append(b, 0)
	}
	b = binary.AppendVarint(b, a.InvPopularity)
	b = binary.AppendVarint(b, a.InvRecency)
	if a.FirstSeen.IsZero() {
		b = append(b, 0)
	} else {
		raw, err := a.FirstSeen.MarshalBinary()
		if err != nil {
			// A zone offset the binary form cannot hold. The instant is what
			// matters, and it is kept in UTC.
			raw, _ = a.FirstSeen.UTC().MarshalBinary()
		}
		b = append(b, 1)
		b = appendString(b, string(raw))
	}
	b = appendString(b, a.Kind)
	b = appendString(b, a.Genre)
	b = binary.AppendVarint(b, int64(a.Score))
	b = binary.AppendVarint(b, int64(a.Ratings))
	b = binary.AppendVarint(b, int64(a.Dated))
	b = appendString(b, a.Session)
	for _, list := range [][]string{a.Platforms, a.Engines, a.Licenses, a.Inputs, a.Languages, a.Access} {
		b = binary.AppendUvarint(b, uint64(len(list)))
		for _, s := range list {
			b = appendString(b, s)
		}
	}
	return b
}

func appendString(b []byte, s string) []byte {
	b = binary.AppendUvarint(b, uint64(len(s)))
	return append(b, s...)
}

var errCodec = errors.New("storage: a listing in a temporary file is damaged")

// assetReader reads the fields one after the other.
type assetReader struct {
	b   []byte
	err error
}

func (r *assetReader) uvarint() uint64 {
	if r.err != nil {
		return 0
	}
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		r.err = errCodec
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *assetReader) varint() int64 {
	if r.err != nil {
		return 0
	}
	v, n := binary.Varint(r.b)
	if n <= 0 {
		r.err = errCodec
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *assetReader) str() string {
	n := r.uvarint()
	if r.err != nil {
		return ""
	}
	if n > uint64(len(r.b)) {
		r.err = errCodec
		return ""
	}
	s := string(r.b[:n])
	r.b = r.b[n:]
	return s
}

func (r *assetReader) byte() byte {
	if r.err != nil {
		return 0
	}
	if len(r.b) == 0 {
		r.err = errCodec
		return 0
	}
	c := r.b[0]
	r.b = r.b[1:]
	return c
}

// decodeAsset reads what encodeAsset wrote into a, which it overwrites.
func decodeAsset(b []byte, a *models.Asset) error {
	r := assetReader{b: b}
	*a = models.Asset{}
	a.GameId = r.str()
	a.Title = r.str()
	a.Author = r.str()
	a.Description = r.str()
	a.Link = r.str()
	a.ThumbUrl = r.str()
	if n := r.uvarint(); n > 0 && r.err == nil {
		if n-1 > uint64(len(r.b)) {
			return errCodec
		}
		a.Tags = make([]string, 0, n-1)
		for i := uint64(0); i < n-1; i++ {
			a.Tags = append(a.Tags, r.str())
		}
	}
	a.Price = r.str()
	a.PayWhatYouWant = r.byte() == 1
	a.InvPopularity = r.varint()
	a.InvRecency = r.varint()
	if r.byte() == 1 {
		raw := r.str()
		if r.err == nil {
			if err := a.FirstSeen.UnmarshalBinary([]byte(raw)); err != nil {
				return fmt.Errorf("%w: %v", errCodec, err)
			}
		}
	}
	a.Kind = r.str()
	a.Genre = r.str()
	a.Score = int(r.varint())
	a.Ratings = int(r.varint())
	a.Dated = int(r.varint())
	a.Session = r.str()
	for _, list := range []*[]string{&a.Platforms, &a.Engines, &a.Licenses, &a.Inputs, &a.Languages, &a.Access} {
		n := r.uvarint()
		if r.err == nil && n > uint64(len(r.b)) {
			return errCodec
		}
		for i := uint64(0); i < n && r.err == nil; i++ {
			*list = append(*list, r.str())
		}
	}
	if r.err != nil {
		return r.err
	}
	if len(r.b) != 0 {
		return fmt.Errorf("%w: %d bytes left over", errCodec, len(r.b))
	}
	return nil
}
