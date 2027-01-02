package templates

import "fmt"

// assetsSentence says how much of itch.io's assets the index holds. Without a
// coverage figure it makes no claim about a share.
func assetsSentence(c Coverage) string {
	if c.Known() {
		return fmt.Sprintf("Assets are collected as completely as possible, currently %d%% of itch.io’s assets.", c.Percent())
	}
	return "Assets are collected as completely as possible."
}

// updateSentence says when the index is rebuilt, without promising a schedule
// that the server does not have.
func updateSentence(f Freshness) string {
	switch {
	case f.DueKnown():
		return "The index updates " + f.Cadence() + "."
	case f.Known():
		return "The index is updated by hand, not on a schedule."
	}
	return "The index is updated from time to time."
}
