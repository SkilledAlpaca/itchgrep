package main

import (
	"fmt"
	"strings"

	"itchgrep/pkg/models"
)

// price describes how one currency is written in itch.io's listings: a
// leading or trailing marker, and whether the amount uses a comma decimal.
type price struct {
	marker   string
	trailing bool
	comma    bool
	whole    bool // no minor unit
}

func (p price) format(whole, cents int) string {
	var amount string
	switch {
	case p.whole:
		amount = fmt.Sprintf("%d", whole*50)
	case p.comma:
		amount = fmt.Sprintf("%d,%02d", whole, cents)
	default:
		amount = fmt.Sprintf("%d.%02d", whole, cents)
	}
	if p.trailing {
		return amount + " " + p.marker
	}
	return p.marker + amount
}

// currencyPrices is every marker money.Parse understands, written the way the
// currency is usually written, so the fixture prices in all of them.
var currencyPrices = []price{
	{marker: "$"}, {marker: "$"}, {marker: "$"}, {marker: "$"},
	{marker: "€", trailing: true, comma: true}, {marker: "£"}, {marker: "¥", whole: true},
	{marker: "₹"}, {marker: "₽"}, {marker: "₩", whole: true}, {marker: "฿"}, {marker: "₺", comma: true},
	{marker: "R"}, {marker: "CA$"}, {marker: "A$"}, {marker: "NZ$"}, {marker: "HK$"}, {marker: "NT$"},
	{marker: "MX$"}, {marker: "R$", comma: true}, {marker: "S$"}, {marker: "CHF"},
	{marker: "zł", trailing: true, comma: true}, {marker: "Kč", trailing: true, whole: true},
	{marker: "Ft", trailing: true, whole: true}, {marker: "lei", trailing: true, comma: true},
	{marker: "kr", trailing: true, whole: true}, {marker: "US$"},
}

// unbroken84 is 84 characters with no break opportunity in it: the longest
// title the layout is held to.
const unbroken84 = "SupercalifragilisticexpialidociousPneumonoultramicroscopicSilicovolcanoconiosisZzzzz"

// tag64 is a 64-character tag, the longest the layout is held to.
const tag64 = "extraordinarily-long-tag-name-that-keeps-going-and-going-for-64c"

func w(title, author string, mod func(*models.Asset)) models.Asset {
	a := models.Asset{
		Title:       title,
		Author:      author,
		Description: "A pack worth searching for, with a description long enough to wrap onto a second line in a card.",
		ThumbUrl:    itchThumb(len(title)*7919 + 100_000),
		Tags:        []string{"2d", "pixel-art"},
	}
	if mod != nil {
		mod(&a)
	}
	return a
}

func manyTags(n int) []string {
	out := make([]string, 0, n)
	for i := 0; i < n && i < len(assetTagPool); i++ {
		out = append(out, assetTagPool[i])
	}
	return out
}

// assetWorstCases are the asset entries that lead the dataset.
func assetWorstCases() []models.Asset {
	out := []models.Asset{
		w(unbroken84, "unbroken", nil),
		w("https://example.com/"+strings.Repeat("a", 64), "linklike", nil),
		w("Tag stress", "tagger", func(a *models.Asset) { a.Tags = []string{tag64, "2d"} }),
		w("حزمة أيقونات بكسل للألعاب", "مطوّر الألعاب", nil),
		w("אוסף אריחים לפיקסל ארט", "סטודיו עברי", nil),
		w("像素艺术地牢图块合集", "像素工作室", nil),
		w("ピクセルアート ダンジョン タイルセット", "ドット絵スタジオ", nil),
		w("🎮🔥 Mega Pack 🚀✨ 👾", "emoji🎉", nil),
		w("👨‍👩‍👧‍👦 Family 🏳️‍🌈 Pack 🇯🇵", "zwj", nil),
		w(`<script>alert("xss")</script>`, `<i>Eve</i>`, func(a *models.Asset) {
			a.Description = `</p><script>alert(1)</script><img src=x onerror=alert(2)> & "quotes" 'single'`
		}),
		w(`"><img src=x onerror=alert(1)>`, `" onmouseover="alert(1)`, func(a *models.Asset) {
			a.Tags = []string{`"><svg onload=alert(1)>`, "2d"}
		}),
		w("&lt;b&gt;bold&lt;/b&gt; &amp; friends", "&amp;co", nil),
		w("No description", "quiet", func(a *models.Asset) { a.Description = "" }),
		w("No thumbnail", "bare", func(a *models.Asset) { a.ThumbUrl = "" }),
		w("Zero tags", "untagged", func(a *models.Asset) { a.Tags = nil }),
		w("Forty tags", "taggy", func(a *models.Asset) { a.Tags = manyTags(40) }),
		w("Huge price", "pricey", func(a *models.Asset) { a.Price = "$99,999,999.99" }),
		w("Huge yen price", "pricey", func(a *models.Asset) { a.Price = "¥999999999" }),
		w("Pay what you want, minimum $0", "generous", func(a *models.Asset) { a.PayWhatYouWant = true }),
		w("Pay what you want, listed at $0", "generous", func(a *models.Asset) { a.Price = "$0"; a.PayWhatYouWant = true }),
		w("Pay $5 or more", "generous", func(a *models.Asset) { a.Price = "$5.00"; a.PayWhatYouWant = true }),
		w("Unreadable currency", "odd", func(a *models.Asset) { a.Price = "¤12.00" }),
		w("Cafe Tileset", "Jose Garcia", nil),
		w("Café Tileset", "José García", nil),
		w("Cafè Tileset", "Josè Garcìa", nil),
		w("Zoe's Sprites", "Zoe", nil),
		w("Zoë's Sprites", "Zoë", nil),
		w("  padded   title  ", "  padded   author ", func(a *models.Asset) { a.Description = "line one\nline two\n\n\tindented" }),
		w("A", "B", nil),
		w("", "", func(a *models.Asset) { a.Description = ""; a.Tags = nil }),
		w("Long description", "wordy", func(a *models.Asset) {
			a.Description = strings.Repeat("A very long description with no end in sight. ", 120)
		}),
		w("Unbroken description", "unbroken", func(a *models.Asset) { a.Description = strings.Repeat("x", 600) }),
	}
	for _, p := range []struct{ label, display string }{
		{"USD", "$4.95"}, {"EUR", "9,97 €"}, {"GBP", "£3.50"}, {"JPY", "¥500"}, {"INR", "₹299.00"},
		{"RUB", "₽499.00"}, {"KRW", "₩5500"}, {"THB", "฿99.00"}, {"TRY", "₺49,99"}, {"ZAR", "R89.00"},
		{"CAD", "CA$6.50"}, {"AUD", "A$7.00"}, {"NZD", "NZ$7.50"}, {"HKD", "HK$38.00"}, {"TWD", "NT$150.00"},
		{"MXN", "MX$85.00"}, {"BRL", "R$19,90"}, {"SGD", "S$6.80"}, {"CHF", "CHF 4.50"}, {"PLN", "12,50 zł"},
		{"CZK", "99 Kč"}, {"HUF", "1490 Ft"}, {"RON", "19,99 lei"}, {"SEK", "49 kr"}, {"USD explicit", "US$5.00"},
	} {
		display := p.display
		out = append(out, w("Priced in "+p.label, "currency", func(a *models.Asset) { a.Price = display }))
	}
	return out
}

// gameWorstCases are the game entries that lead the games.
func gameWorstCases() []models.Asset {
	g := func(title, author, genre string, mod func(*models.Asset)) models.Asset {
		return w(title, author, func(a *models.Asset) {
			a.Genre = genre
			a.Tags = []string{"horror", "2d"}
			if mod != nil {
				mod(a)
			}
		})
	}
	return []models.Asset{
		g(unbroken84, "unbroken", "Action", nil),
		g("نص مرعب: لعبة رعب", "مطوّر", "Visual Novel", nil),
		g("ホラーゲーム 夜の学校", "ホラー工房", "Adventure", nil),
		g("🎃👻 Spooky Night 🕯️", "boo🎉", "Survival", nil),
		g(`<img src=x onerror=alert(1)> The Game`, `<b>Mallory</b>`, "Puzzle", nil),
		g("A game with no genre", "nogenre", "", nil),
		g("A game with a very long genre label", "wordy", "Visual Novel / Dating Sim / Horror / Roguelike / Interactive Fiction", nil),
		g("No thumbnail game", "bare", "Platformer", func(a *models.Asset) { a.ThumbUrl = "" }),
		g("No description game", "quiet", "Action", func(a *models.Asset) { a.Description = "" }),
		g("Zero tag game", "untagged", "Strategy", func(a *models.Asset) { a.Tags = nil }),
		g("Café Quest", "José García", "Role Playing", nil),
		g("Cafe Quest", "Jose Garcia", "Role Playing", nil),
		g("Expensive game", "pricey", "Simulation", func(a *models.Asset) { a.Price = "$999.99" }),
		g("Pay what you want game", "generous", "Other", func(a *models.Asset) { a.PayWhatYouWant = true }),
		g("Euro game", "euro", "Racing", func(a *models.Asset) { a.Price = "14,99 €" }),
	}
}

var (
	adjectives = []string{"Ancient", "Neon", "Tiny", "Mega", "Moody", "Rustic", "Cosmic", "Haunted", "Cozy", "Gritty", "Lo-fi", "Vector", "Hand-drawn", "Isometric", "Modular", "Animated", "Retro", "Stylized", "Low-poly", "Painterly"}
	// Subjects are what a pack contains versus what a game is about, so
	// titles read plausibly for each catalog.
	assetSubjects = []string{"Dungeon", "Forest", "UI", "Platformer", "Character", "Sci-fi", "Icon", "Tileset", "Sound Effect", "Font", "Particle", "Weapon", "Town", "Cave", "Spaceship", "Portrait"}
	gameSubjects  = []string{"Dungeon", "Farm", "Heist", "Mystery", "Tower", "Arena", "Voyage", "Garden", "Kingdom", "Station", "Circus", "Lighthouse", "Orchard", "Rail", "Monastery", "Marsh"}
	titleTails    = []string{"Pack", "Kit", "Bundle", "Collection", "Set", "Starter", "Pro", "Deluxe", "Jam Edition", "Remix", "Essentials", "Mini", "Vol. 2", "Complete"}
	firstNames    = []string{"Ana", "Bo", "Cy", "Dee", "Eli", "Fay", "Gus", "Hal", "Ivy", "Jun", "Kai", "Lou", "Mae", "Ned", "Oda", "Pia", "Quin", "Rex", "Sol", "Tia"}
	lastNames     = []string{"Vale", "Frost", "Marsh", "Okafor", "Lindqvist", "Tanaka", "Moreau", "Quill", "Reyes", "Novak", "Haas", "Bell"}
	studioTails   = []string{"Studio", "Games", "Works", "Labs", "Pixels", "Audio", "Soft", "Collective"}
	genres        = []string{"Action", "Adventure", "Visual Novel", "Puzzle", "Platformer", "Role Playing", "Simulation", "Strategy", "Survival", "Shooter", "Racing", "Card Game", "Educational", "Fighting", "Interactive Fiction", "Rhythm", "Sports", "Other"}
	thumbColors   = []string{"#1c1714", "#f2a54a", "#3b6e8f", "#8f3b4a", "#4a8f5c", "#6b5b95", "#c9c1b5"}

	descriptionWords = []string{"clean", "ready", "to", "use", "assets", "for", "your", "next", "game", "jam", "with", "layered", "source", "files", "and", "a", "commercial", "license", "handcrafted", "tiles", "sprites", "sounds", "pixel", "perfect", "animated", "modular", "royalty", "free", "included", "bonus", "palette", "swaps"}

	assetTagPool = []string{"2d", "3d", "pixel-art", "sprites", "tileset", "fonts", "music", "sound-effects", "icons", "ui", "gui", "textures", "fantasy", "sci-fi", "platformer", "top-down", "isometric", "characters", "animation", "vfx", "backgrounds", "environment", "rpg", "horror", "cyberpunk", "low-poly", "hand-drawn", "vector", "cc0", "royalty-free", "godot", "unity", "unreal-engine", "gamemaker", "rpg-maker", "construct", "ambient", "chiptune", "voxel", "monsters", "weapons", "vehicles", "buildings", "nature", "space", "medieval", "modern", "retro", "cute", "dark"}
)
