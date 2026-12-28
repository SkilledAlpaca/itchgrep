package storage

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"itchgrep/pkg/models"
)

// GameTagsFileName holds what reading each game's own itch.io page found; see
// models.GameTagFile and ADR 0012.
const (
	GameTagsFileName     = "gametags.json"
	gameTagsLockFileName = "gametags.lock"
)

// PutGameTags writes the readings atomically.
func PutGameTags(f models.GameTagFile) error {
	f.Version = models.NewGameTagFile().Version
	return writeJSON(GameTagsFileName, f)
}

// GetGameTags returns the stored readings. A missing file is an empty set, not
// an error: nothing has been read yet. A file that exists but does not parse is
// moved aside, like history.json, and also read as empty: the readings are a
// cache of pages that can be read again, and a publish must never stop for them.
func GetGameTags() models.GameTagFile {
	var f models.GameTagFile
	if _, err := readJSON(GameTagsFileName, &f); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			renameCorruptAside(GameTagsFileName)
		}
		return models.NewGameTagFile()
	}
	if f.Games == nil {
		f.Games = map[string]models.GameTagReading{}
	}
	return f
}

// GamesVocabulary is the slugs of itch.io's games tag vocabulary in tags.json.
func GamesVocabulary() map[string]struct{} {
	tags, _, err := GetTags()
	if err != nil {
		return nil
	}
	vocab := make(map[string]struct{}, len(tags))
	for _, t := range tags {
		if t.Catalog == models.KindGames {
			vocab[t.Slug] = struct{}{}
		}
	}
	return vocab
}

// ApplyGameTags merges the stored page readings into the games' tags, in place
// (models.MergeGameTags). It is idempotent and never fails: a missing or corrupt file means no readings.
func ApplyGameTags(assets []models.Asset) {
	f := GetGameTags()
	if len(f.Games) == 0 {
		return
	}
	models.MergeGameTags(assets, f, GamesVocabulary())
}

// LockGameTags takes the exclusive lock on the readings file for one process
// and reports false when another process (a scheduled stage, or a manual run of
// dataservice game-tags) holds it. The lock goes when the returned function is
// called or the process ends.
func LockGameTags() (unlock func(), ok bool, err error) {
	if err := os.MkdirAll(Dir(), 0o755); err != nil {
		return nil, false, fmt.Errorf("os.MkdirAll: %w", err)
	}
	f, err := os.OpenFile(pathTo(gameTagsLockFileName), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, false, fmt.Errorf("opening the lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("flock: %w", err)
	}
	return func() { f.Close() }, true, nil
}

// GameTagsStamp is assets.json's modification time as the readings' publish
// identity, or zero when nothing is published.
func GameTagsStamp() int64 {
	t, err := GetAssetsUpdateTime()
	if err != nil {
		return 0
	}
	return t.UnixNano()
}
