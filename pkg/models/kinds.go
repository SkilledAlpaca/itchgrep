package models

// The six categories beyond game assets and games (ADR 0022). Each value is the
// short word the ?kind= parameter, the indexed keyword and the facet labels all
// use, so one list speaks for every part of the site. The words differ from
// itch.io's category paths for two of them: itch.io says physical-games and
// game-mods, and the address says physical and mods.
const (
	KindTools       = "tools"
	KindBooks       = "books"
	KindComics      = "comics"
	KindSoundtracks = "soundtracks"
	KindPhysical    = "physical"
	KindMods        = "mods"
)

// MoreKinds is the six categories in the order the tabs show them. Misc is not
// here: it is never offered and never published.
var MoreKinds = []string{KindTools, KindBooks, KindComics, KindSoundtracks, KindPhysical, KindMods}

// NumKinds is how many catalogs there can be: assets, games and the six more.
const NumKinds = 8

// KindIndex numbers a catalog: assets 0, games 1, then the six in MoreKinds
// order from 2. It is -1 for anything else. Counters of listings per catalog are
// arrays of NumKinds indexed by it.
func KindIndex(kind string) int {
	switch kind {
	case KindAssets:
		return 0
	case KindGames:
		return 1
	}
	for i, k := range MoreKinds {
		if k == kind {
			return i + 2
		}
	}
	return -1
}

// KindAt is the catalog with this number, the reverse of KindIndex; "" past the
// end.
func KindAt(i int) string {
	switch {
	case i == 0:
		return KindAssets
	case i == 1:
		return KindGames
	case i >= 2 && i < NumKinds:
		return MoreKinds[i-2]
	}
	return ""
}

// ValidKind reports whether kind is a catalog the ?kind= parameter accepts.
func ValidKind(kind string) bool { return KindIndex(kind) >= 0 }

// IsMoreKind reports whether kind is one of the six more categories.
func IsMoreKind(kind string) bool { return KindIndex(kind) >= 2 }

// KindLabel is the name of a catalog as its tab shows it.
func KindLabel(kind string) string {
	switch kind {
	case KindAssets:
		return "Assets"
	case KindGames:
		return "Games"
	case KindTools:
		return "Tools"
	case KindBooks:
		return "Books"
	case KindComics:
		return "Comics"
	case KindSoundtracks:
		return "Soundtracks"
	case KindPhysical:
		return "Physical games"
	case KindMods:
		return "Game mods"
	}
	return ""
}

// KindNoun is what one listing of a catalog is called, singular and plural, in
// lower case, for counts and sentences: "3 tools", "1 comic".
func KindNoun(kind string) (singular, plural string) {
	switch kind {
	case KindAssets:
		return "asset", "assets"
	case KindGames:
		return "game", "games"
	case KindTools:
		return "tool", "tools"
	case KindBooks:
		return "book", "books"
	case KindComics:
		return "comic", "comics"
	case KindSoundtracks:
		return "soundtrack", "soundtracks"
	case KindPhysical:
		return "physical game", "physical games"
	case KindMods:
		return "game mod", "game mods"
	}
	return "result", "results"
}

// KindOfCategory maps the category path itch.io gives a listing page (its
// Category row links to /tools, /physical-games, ...) to a catalog. Only the six
// more categories map: games and game assets come from their own paths, and misc
// and anything else are not published.
func KindOfCategory(slug string) (string, bool) {
	switch slug {
	case "tools":
		return KindTools, true
	case "books":
		return KindBooks, true
	case "comics":
		return KindComics, true
	case "soundtracks":
		return KindSoundtracks, true
	case "physical-games":
		return KindPhysical, true
	case "game-mods":
		return KindMods, true
	}
	return "", false
}

// CategoryOfKind is the reverse of KindOfCategory, "" for a catalog that is not
// one of the six.
func CategoryOfKind(kind string) string {
	switch kind {
	case KindTools:
		return "tools"
	case KindBooks:
		return "books"
	case KindComics:
		return "comics"
	case KindSoundtracks:
		return "soundtracks"
	case KindPhysical:
		return "physical-games"
	case KindMods:
		return "game-mods"
	}
	return ""
}

// IsAsset reports whether the listing is a game asset pack: the catalog of an
// entry with no Kind, which predates the field.
func (a Asset) IsAsset() bool { return IsAssetKind(a.Kind) }

// IsAssetKind reports whether a kind names the game assets catalog, where an
// empty kind counts as assets.
func IsAssetKind(kind string) bool { return kind == "" || kind == KindAssets }

// IsMore reports whether the listing is in one of the six more categories.
func (a Asset) IsMore() bool { return IsMoreKind(a.Kind) }

// Scanned reports whether the listing was published from the full catalog scan
// alone: a game or a listing of a more category with no rank of its own. Assets
// are never scanned listings.
func (a Asset) Scanned() bool { return !a.IsAsset() && a.Unranked() }
