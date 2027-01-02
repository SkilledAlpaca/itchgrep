package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"itchgrep/internal/logging"
)

// GetRecentTagCounts returns the newest n readable weeks of tag counts, oldest
// week first: one entry per ISO week (UTC), each the last publish of its week, at
// most 104 in all (pass math.MaxInt for every one). It opens the newest files and
// stops once it has n, so a page that needs the last few weeks costs two files,
// not a hundred and four. A file that is damaged or newer than this build is
// moved aside and skipped, and the next older week takes its place. A folder that
// does not exist is no weeks and no error.
//
// Every tag is here as the publish counted it, explicit ones included
// (models.IsExplicitTag): hiding them is for the page that shows the counts, as
// the tag pages hide explicit listings by default. Tags with fewer than
// TagCountsMinListings listings in a week are not stored; TagCountSet.DistinctTags
// says how many there were. Games the catalog scan alone found are counted apart
// in GamesUnranked, so a large import does not look like a trend in Games.
func GetRecentTagCounts(n int) ([]TagCountsWeek, error) {
	if n <= 0 {
		return nil, nil
	}
	dir := tagCountsDir()
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("os.Stat %s: %w", dir, err)
	}
	names := tagCountWeekFiles(dir)
	var weeks []TagCountsWeek
	for i := len(names) - 1; i >= 0 && len(weeks) < n; i-- {
		path := filepath.Join(dir, names[i])
		w, err := readTagCountsWeek(path)
		if err == nil && w.Week != strings.TrimSuffix(names[i], tagCountsFileExt) {
			err = fmt.Errorf("the file is for week %q", w.Week)
		}
		if err != nil {
			logging.Error("The weekly tag counts %s could not be used: %v", path, err)
			moveAside(path)
			continue
		}
		weeks = append(weeks, w)
	}
	for i, j := 0, len(weeks)-1; i < j; i, j = i+1, j-1 {
		weeks[i], weeks[j] = weeks[j], weeks[i]
	}
	return weeks, nil
}

// TagCountsStamp names the newest weekly file and when it was written, or is ""
// when there is none. It costs one directory read and no file read, so a page
// built from the counts can ask whether a publish has added a week since.
func TagCountsStamp() string {
	dir := tagCountsDir()
	names := tagCountWeekFiles(dir)
	if len(names) == 0 {
		return ""
	}
	newest := names[len(names)-1]
	info, err := os.Stat(filepath.Join(dir, newest))
	if err != nil {
		return newest
	}
	return fmt.Sprintf("%s@%d", newest, info.ModTime().UnixNano())
}

// PutTagCountsWeek saves one week's entry, replacing the file of that week. A
// publish does this itself; it is exported for tools and tests that need a
// folder of weeks without publishing.
func PutTagCountsWeek(w TagCountsWeek) error { return putTagCounts(w) }
