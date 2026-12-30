package main

import (
	"context"
	"fmt"
	"time"

	"itchgrep/internal/fetcher"
	"itchgrep/internal/logging"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
)

// A light run only sights part of the catalog, so a published asset it did not
// see is not thereby gone. These steps decide which unsighted assets are worth a
// page check and what the page's answer means. Only a clear answer removes one:
// anything else keeps the asset until a later run can ask again.

// maxRemovalReads is the most candidates one run reads pages for, dropped assets
// first. The rest wait for the next run.
const maxRemovalReads = 3000

// refusalStreak is how many refused or unavailable answers in a row end the
// checks: the site is turning the dataservice away, and further answers say
// nothing about the pages.
const refusalStreak = 5

// neverListedCycles is how many weekly cycles of a rotation an asset the sitemap
// never listed may go unseen before its page is asked about. The rotation puts
// each such asset in one part, so each is asked about once a cycle at most, and
// only once its first sighting is older than the whole cycle.
const neverListedCycles = 1

// removalCandidate is an unsighted published asset whose page is worth reading.
type removalCandidate struct {
	id, link string
	// dropped says the sitemap listed the link once and no longer does; false is
	// an asset the sitemap never listed.
	dropped bool
}

// removalCandidates picks, from the published assets, those the run did not
// sight and whose page it should read:
//   - dropped from the sitemap (listed once, missing from the last two complete
//     reads): all of them, since that is what the sitemap rule already treats
//     as removed;
//   - never listed in the sitemap: the ones of this part of the rotation
//     (fetcher.LightPart), when the asset was first seen more than a whole
//     rotation ago, so a new asset is not asked about before the sitemap has had
//     its chance, and each is asked about once per rotation.
//
// An asset sighted this run, a game, one without a link and one whose link the
// sitemap still lists is never a candidate.
func removalCandidates(prev []models.Asset, sighted map[string]struct{}, states func(links []string) ([]storage.LinkState, error), part, parts int, now time.Time) ([]removalCandidate, error) {
	var unsighted []models.Asset
	for i := range prev {
		a := prev[i]
		if a.KindOrAsset() != models.KindAssets || a.Link == "" || a.GameId == "" {
			continue
		}
		if _, ok := sighted[a.GameId]; ok {
			continue
		}
		unsighted = append(unsighted, a)
	}
	if len(unsighted) == 0 {
		return nil, nil
	}
	links := make([]string, len(unsighted))
	for i, a := range unsighted {
		links[i] = a.Link
	}
	st, err := states(links)
	if err != nil {
		return nil, err
	}
	var dropped, never []removalCandidate
	cycle := time.Duration(parts*neverListedCycles) * 7 * 24 * time.Hour
	for i, a := range unsighted {
		switch st[i] {
		case storage.LinkDropped:
			dropped = append(dropped, removalCandidate{id: a.GameId, link: a.Link, dropped: true})
		case storage.LinkNever:
			if fetcher.LightPart(a.GameId, parts) != part {
				continue
			}
			if !a.FirstSeen.IsZero() && now.Sub(a.FirstSeen) < cycle {
				continue
			}
			never = append(never, removalCandidate{id: a.GameId, link: a.Link})
		}
	}
	out := append(dropped, never...)
	if len(out) > maxRemovalReads {
		logging.Info("Light crawl: %d removal candidates, reading %d; the rest wait for the next run", len(out), maxRemovalReads)
		out = out[:maxRemovalReads]
	}
	return out, nil
}

// removalVerdict is what a page's answer means for the asset.
type removalVerdict int

const (
	// verdictKeep is every answer that does not show the asset gone.
	verdictKeep removalVerdict = iota
	// verdictRemove is a page that is gone, asks not to be indexed, now shows a
	// different listing, or is in another category: it is no longer this asset. A
	// listing that became a game comes back through the games phase or the scan.
	verdictRemove
)

// removalNomination is a candidate a page check found gone or moved.
type removalNomination struct {
	removalCandidate
	verdict removalVerdict
	reason  string
}

// removalEnv is what the checks need from outside.
type removalEnv struct {
	// fetch reads a listing page: fetcher.FetchListing, or a fake.
	fetch func(ctx context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome)
	// knownLink is a page that is known to be there, read first to show the site
	// is answering this process; an empty one means the checks cannot be trusted.
	// knownID is the id it must answer with. It must also name the category
	// game-assets through its Category row, which shows the parser still reads
	// the markup the checks depend on.
	knownLink, knownID string
}

// knownPageHolds reports whether the known page answered as it must: ok, with
// its own id, and a Category row that names game-assets. A page that answers ok
// and reads differently shows the markup changed, and then no answer about
// another page's category means anything.
func (env removalEnv) knownPageHolds(l fetcher.Listing, outcome fetcher.ListingOutcome) (bool, string) {
	switch {
	case outcome != fetcher.ListingOK:
		return false, fmt.Sprintf("answered %s, not ok", outcomeText(outcome))
	case l.ID != env.knownID:
		return false, fmt.Sprintf("answered id %q, not %q", l.ID, env.knownID)
	case !l.CategoryFound || l.Category != "game-assets":
		return false, fmt.Sprintf("answered category %q (found: %t), not game-assets", l.Category, l.CategoryFound)
	}
	return true, ""
}

// confirmRemovals reads each candidate's page, one at a time, and returns the
// nominations: the ones whose answer shows them gone or moved. It reads the
// known page first, and again at the end, and returns nothing, with an error, if
// either is not a complete read of that page as an asset (removalEnv.knownPageHolds);
// and returns nothing, with an error, after refusalStreak
// refused or unavailable answers in a row. It also returns how many pages it
// read.
func confirmRemovals(ctx context.Context, env removalEnv, cands []removalCandidate) (noms []removalNomination, read int, err error) {
	if len(cands) == 0 {
		return nil, 0, nil
	}
	if env.knownLink == "" {
		return nil, 0, fmt.Errorf("no known page to test the site with")
	}
	kl, koutcome := env.fetch(ctx, env.knownLink)
	if ok, why := env.knownPageHolds(kl, koutcome); !ok {
		return nil, 1, fmt.Errorf("the known page %s %s", env.knownLink, why)
	}
	read = 1
	streak := 0
	for _, cand := range cands {
		if ctx.Err() != nil {
			return nil, read, ctx.Err()
		}
		l, outcome := env.fetch(ctx, cand.link)
		read++
		switch outcome {
		case fetcher.ListingRefused, fetcher.ListingUnavailable:
			streak++
			if streak >= refusalStreak {
				return nil, read, fmt.Errorf("%d answers in a row were %s", streak, outcomeText(outcome))
			}
			continue
		case fetcher.ListingAborted:
			return nil, read, ctx.Err()
		}
		streak = 0
		n := removalNomination{removalCandidate: cand, reason: outcomeText(outcome)}
		switch outcome {
		case fetcher.ListingGone, fetcher.ListingNoIndex:
			n.verdict = verdictRemove
		case fetcher.ListingOK:
			switch {
			case l.ID != cand.id:
				n.verdict, n.reason = verdictRemove, fmt.Sprintf("ok, now id %s", l.ID)
			case !l.CategoryFound:
				// No Category row, or one whose link names nothing known: the
				// markup may have changed, which says nothing about this asset.
				n.reason = "ok, no category found"
			case l.Category != "game-assets":
				n.verdict, n.reason = verdictRemove, fmt.Sprintf("ok, now category %s", l.Category)
			}
		}
		if n.verdict != verdictKeep {
			noms = append(noms, n)
		}
	}
	// And again at the end: a site that began refusing midway taught the run
	// nothing about the pages it answered after that.
	read++
	kl, koutcome = env.fetch(ctx, env.knownLink)
	if ok, why := env.knownPageHolds(kl, koutcome); !ok {
		return nil, read, fmt.Errorf("the known page %s %s after the checks", env.knownLink, why)
	}
	return noms, read, nil
}

// outcomeText is how a log line spells a page check's outcome.
func outcomeText(o fetcher.ListingOutcome) string {
	switch o {
	case fetcher.ListingOK:
		return "ok"
	case fetcher.ListingGone:
		return "gone"
	case fetcher.ListingRestricted:
		return "restricted"
	case fetcher.ListingNoIndex:
		return "noindex"
	case fetcher.ListingNoPanel:
		return "nopanel"
	case fetcher.ListingRefused:
		return "refused"
	case fetcher.ListingUnavailable:
		return "unavailable"
	case fetcher.ListingFailed:
		return "failed"
	case fetcher.ListingRejected:
		return "rejected"
	case fetcher.ListingAborted:
		return "aborted"
	}
	return fmt.Sprintf("outcome %d", int(o))
}

// logNominations is what a run with LIGHT_CRAWL_REMOVE off does with them: it
// says what it would have done and applies nothing.
func logNominations(noms []removalNomination) {
	for _, n := range noms {
		logging.Info("Light crawl: nominated %s for removal: %s, page answered %s (dropped from the sitemap: %t)", n.id, n.link, n.reason, n.dropped)
	}
}
