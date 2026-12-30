package storage

import (
	"errors"
	"os"
	"time"

	"itchgrep/internal/logging"
)

// DailyFileName is the daily new-listings state (ADR 0018). A build that does not
// know the file never reads it.
const DailyFileName = "daily.json"

// DailyView is where a daily read of one newest view stopped last time: Mark is
// the median listing id of page 1 at the last complete read of that view, and At
// is when that read was. The next read of the view stops at the first batch of
// pages whose median id is under Mark.
//
// Tried is when the weekly read of a game tag last tried its view, complete or not.
// The tags are read the longest untried first, so a tag that keeps failing goes to
// the back of the line after each try, and does not hold the healthy ones up. Mark
// and At move only on a complete, stored view.
type DailyView struct {
	Mark  uint64    `json:",omitempty"`
	At    time.Time `json:",omitzero"`
	Tried time.Time `json:",omitzero"`
}

// DailyState is what the daily reads and the weekly update keep between runs.
// Every field is left out when empty.
type DailyState struct {
	// Views holds a DailyView per newest view, keyed by catalog name.
	Views map[string]DailyView `json:",omitempty"`

	// TriedAt is when a daily read last ended, complete or not, so a read that
	// failed is not tried again at the next scheduler check.
	TriedAt time.Time `json:",omitzero"`

	// Tags holds the mark of the weekly newest view of each game tag, by tag slug:
	// the median id of page 1 of that tag's view at the last read of it that was
	// complete and stored, and when it was. A tag has a mark of its own, so a view
	// that failed one week does not hold the others back.
	Tags map[string]DailyView `json:",omitempty"`

	// WeeklyAt is when the last weekly check ran. The new listings it counts are
	// the ones found since.
	WeeklyAt time.Time `json:",omitzero"`
}

// LastComplete is the time of the last complete daily read of the named views:
// the oldest of their times, and zero when any of them has never been read.
func (s DailyState) LastComplete(views ...string) time.Time {
	var oldest time.Time
	for _, name := range views {
		v, ok := s.Views[name]
		if !ok || v.At.IsZero() {
			return time.Time{}
		}
		if oldest.IsZero() || v.At.Before(oldest) {
			oldest = v.At
		}
	}
	return oldest
}

// GetDaily returns the daily state. A missing or unreadable file is an empty
// state: the next read then has no marks and reads whole views, which costs
// requests and never loses a listing.
func GetDaily() (DailyState, error) {
	var s DailyState
	if _, err := readJSON(DailyFileName, &s); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			logging.Warning("%s could not be read (%v); the daily reads start without marks", DailyFileName, err)
		}
		return DailyState{}, nil
	}
	return s, nil
}

// PutDaily writes the daily state.
func PutDaily(s DailyState) error { return writeJSON(DailyFileName, s) }
