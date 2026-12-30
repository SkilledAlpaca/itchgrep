package storage

import (
	"itchgrep/internal/logging"
	"itchgrep/internal/spool"
	"itchgrep/pkg/models"
)

// NewSpoolRun makes a folder for the temporary files of one publish or repair,
// in the data directory (never /tmp, which can be memory). Close removes it,
// whether the work succeeded or failed; CleanSpool removes the folders of
// processes that died.
func NewSpoolRun() (*spool.Run, error) { return spool.NewRun(Dir()) }

// CleanSpool removes the temporary folders that no running process holds, which
// is what a process that was killed in the middle of a publish leaves. The
// dataservice calls it at start and when it takes the publish lock. A folder a
// running process still uses is never removed.
func CleanSpool() int {
	n := spool.CleanStale(Dir())
	if n > 0 {
		logging.Info("Removed %d temporary folder(s) left in %s by a process that did not finish", n, spool.Root(Dir()))
	}
	return n
}

// Space needed for a publish, as multiples of the size of its spool file, which
// is the size of the whole list in the compact form the spool uses. They come
// from the measurements in ADR 0015 (at 2.2 million listings the spool file is
// about 0.8 GB, assets.json 1.06 GB, the index 1.3 GB and listings.dat 1.2 GB;
// the new index, listings.dat and assets.json together came to 4.45 times the
// spool file there and 5.84 times on 250,000 synthetic listings) and are rounded
// up.
const (
	// spoolSortFactor is the spool file and the runs of the sort that builds it,
	// which exist together before the runs are removed.
	spoolSortFactor = 2.3
	// buildFactor is what the build adds beside the spool file: the staging
	// index and its listings.dat, whatever the sort of the titles needs, and
	// the new assets.json that is written once the index is published. The
	// old index and assets.json stay on disk meanwhile, and the webserver may
	// hold the old index's space after it is replaced, so none is counted free.
	buildFactor = 6.0
	// assetsFactor bounds the new assets.json from the spool file (1.33 times at
	// the full size; JSON spells every field out, so a list of small listings
	// grows more). It is checked once the index is built, when what is still
	// free is known.
	assetsFactor = 2.0
	// spaceMargin is added to every estimate.
	spaceMargin = 256 << 20
)

// CheckSpoolSpace refuses, with an error that wraps spool.ErrNoSpace, when the
// data directory's volume has too little free space for a spool file that will
// be about listBytes long (and the sort that makes it), before any is written.
func CheckSpoolSpace(listBytes int64, what string) error {
	return spool.CheckSpace(Dir(), uint64(float64(listBytes)*spoolSortFactor)+spaceMargin, what)
}

// CheckBuildSpace refuses, with an error that wraps spool.ErrNoSpace, when the
// volume has too little free space to build the index and write assets.json
// from a spool file of spoolBytes, which is checked before the build starts and
// so before anything published is touched.
func CheckBuildSpace(spoolBytes int64, what string) error {
	return spool.CheckSpace(Dir(), uint64(float64(spoolBytes)*buildFactor)+spaceMargin, what)
}

// CheckAssetsSpace refuses, with an error that wraps spool.ErrNoSpace, when the
// volume has too little free space to write assets.json for a list held in a
// spool file of spoolBytes. It is checked after the index is built and before it
// is published, so that a full disk is found while the published data is still
// untouched: once the index is published, assets.json has to follow.
func CheckAssetsSpace(spoolBytes int64, what string) error {
	return spool.CheckSpace(Dir(), uint64(float64(spoolBytes)*assetsFactor)+spaceMargin, what+" (writing assets.json)")
}

// orderedSource reads a source in the order given: the listing at position i is
// the source's listing order[i].
type orderedSource struct {
	src   AssetSource
	order []int32
}

func (o orderedSource) Len() int { return len(o.order) }

func (o orderedSource) Each(fn func(i int, a *models.Asset) error) error {
	var a models.Asset
	for i, p := range o.order {
		if err := o.src.At(int(p), &a); err != nil {
			return err
		}
		if err := fn(i, &a); err != nil {
			return err
		}
	}
	return nil
}
