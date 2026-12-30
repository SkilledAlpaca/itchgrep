package storage

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLinkStates(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	now := time.Now()
	// Generations 1 to 5, a link seen last in each of 3, 4 and 5, and one never seen.
	for gen := 1; gen <= 5; gen++ {
		var ls []string
		if gen <= 3 {
			ls = append(ls, "https://old.itch.io/three")
		}
		if gen <= 4 {
			ls = append(ls, "https://old.itch.io/four")
		}
		ls = append(ls, "https://old.itch.io/five")
		_, err := c.AddLinks(ls, gen)
		require.NoError(t, err)
		_, err = c.FinishSitemap(gen, 100, true, now.Add(time.Duration(gen)*time.Hour))
		require.NoError(t, err)
	}
	meta, err := c.Meta()
	require.NoError(t, err)
	require.Equal(t, 5, meta.Gen)

	got, err := c.LinkStates([]string{
		"https://old.itch.io/five",
		"https://old.itch.io/four/",
		"https://OLD.itch.io/three",
		"https://old.itch.io/never",
		"not a link",
	})

	require.NoError(t, err)
	assert.Equal(t, []LinkState{LinkListed, LinkListed, LinkDropped, LinkNever, LinkNever}, got,
		"seen in generation 4 or 5 is listed, in 3 is dropped, absent or unreadable is never listed; the form of the link does not matter")
}

func TestLinkStatesBeforeTheFirstCompleteRead(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, err := c.AddLinks([]string{"https://a.itch.io/one"}, 1)
	require.NoError(t, err)
	meta, err := c.Meta()
	require.NoError(t, err)
	require.Zero(t, meta.Gen)

	got, err := c.LinkStates([]string{"https://a.itch.io/one", "https://a.itch.io/two"})

	require.NoError(t, err)
	assert.Equal(t, []LinkState{LinkListed, LinkNever}, got, "nothing can have dropped out before a read is complete")
}

func TestLinkStatesOfNothing(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)

	got, err := c.LinkStates(nil)

	require.NoError(t, err)
	assert.Empty(t, got)
}
