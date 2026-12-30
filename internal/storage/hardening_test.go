package storage

import (
	"os"
	"testing"

	"itchgrep/internal/spool"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAChangedByteInTheListFileIsFoundByEachAndByOffset(t *testing.T) {
	f := spooled(t, varied(40))
	raw, err := os.ReadFile(f.Path())
	require.NoError(t, err)
	// A byte inside the payload of listing 17, whatever the encoding puts there.
	at := int(f.off[17]+f.off[18]) / 2
	raw[at] ^= 0x55
	require.NoError(t, os.WriteFile(f.Path(), raw, 0o644))

	var a models.Asset
	require.NoError(t, f.At(16, &a), "the listing before it is fine")
	err = f.At(17, &a)
	require.ErrorIs(t, err, spool.ErrChecksum, "a changed byte must not decode as a different listing")
	require.NoError(t, f.At(18, &a))

	seen := 0
	err = f.Each(func(i int, _ *models.Asset) error { seen++; return nil })
	require.ErrorIs(t, err, spool.ErrChecksum)
	assert.Equal(t, 17, seen, "the read stopped at the damaged listing")
}
