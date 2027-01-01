package main

import (
	"fmt"
	"math/rand/v2"
	"slices"

	"itchgrep/pkg/models"
)

// The categories and the page details are generated from a stream of their own,
// seeded from the same seed, so asking for neither leaves every other listing
// byte for byte as it was.

var (
	fixtureEngines  = []string{"Godot", "Unity", "Unreal Engine", "RPG Maker", "GameMaker", "Ren'Py", "Twine", "Construct"}
	fixtureLicenses = []string{"CC0", "CC BY", "CC BY-SA", "MIT", "Commercial use", "All rights reserved"}
)

// addMore appends o.More listings for each more category, led by the card shapes
// that are hardest to lay out.
func addMore(out []models.Asset, o options) []models.Asset {
	if o.More <= 0 || o.Legacy {
		return out
	}
	rng := rand.New(rand.NewPCG(o.Seed^0x5bd1e995, o.Seed+7))
	g := &generator{rng: rng, now: o.Now, used: map[string]int{}, cap: tagCap(o.Games)}
	for ki, kind := range models.MoreKinds {
		for i := 0; i < o.More; i++ {
			a := g.ordinary(models.KindAssets)
			a.Title = fmt.Sprintf("%s %s %s", g.pick(adjectives), moreSubject(kind, g), g.pick(titleTails))
			a.GameId = fmt.Sprintf("%d", 7_000_000+int64(ki)*1_000_000+int64(i))
			a.Kind = kind
			a.InvPopularity = int64(i)/36 + 1
			a.Link = fmt.Sprintf("https://%s.itch.io/%s-%d", slugOf(a.Author), slugOf(a.Title), i)
			out = append(out, a)
		}
	}
	return out
}

func moreSubject(kind string, g *generator) string {
	list := map[string][]string{
		"tools":       {"Level Editor", "Sprite Packer", "Dialogue Tool", "Tile Mapper"},
		"books":       {"Field Guide", "Rulebook", "Zine", "Sourcebook"},
		"comics":      {"Chronicles", "Short Stories", "Strips", "Anthology"},
		"soundtracks": {"Soundtrack", "Battle Themes", "Ambient Pack", "Chiptune Album"},
		"physical":    {"Board Game", "Card Deck", "Print Kit", "Dice Set"},
		"mods":        {"Overhaul", "Texture Pack", "Expansion", "Total Conversion"},
	}[kind]
	return g.pick(list)
}

// addDetails gives about a third of the listings a score, a rating count, a
// date (a day in the last 400, from the listing's place, not from the stream),
// and the page details. A few have a score and no count in the data and the card
// then shows nothing, which the page tests rely on.
func addDetails(all []models.Asset, o options) {
	if !o.Details || o.Legacy {
		return
	}
	rng := rand.New(rand.NewPCG(o.Seed^0x2545f491, o.Seed+13))
	for i := range all {
		a := &all[i]
		if rng.IntN(3) != 0 {
			continue
		}
		a.Ratings = 1 + rng.IntN(150)
		a.Score = 20 + rng.IntN(31)
		if rng.IntN(5) == 0 {
			a.Score, a.Ratings = 45+rng.IntN(6), 5+rng.IntN(46)
		}
		for _, p := range models.Platforms {
			if rng.IntN(3) == 0 {
				a.Platforms = append(a.Platforms, p.Slug)
			}
		}
		if rng.IntN(2) == 0 {
			a.Engines = []string{fixtureEngines[rng.IntN(len(fixtureEngines))]}
		}
		if rng.IntN(2) == 0 {
			a.Licenses = []string{fixtureLicenses[rng.IntN(len(fixtureLicenses))]}
		}
		if rng.IntN(2) == 0 {
			a.Session = models.Sessions[rng.IntN(len(models.Sessions))].Slug
		}
		for _, in := range models.Inputs {
			if rng.IntN(4) == 0 {
				a.Inputs = append(a.Inputs, in.Slug)
			}
		}
		a.Languages = []string{"en"}
		if l := models.Languages[rng.IntN(len(models.Languages))].Slug; rng.IntN(2) == 0 && !slices.Contains(a.Languages, l) {
			a.Languages = append(a.Languages, l)
		}
		for _, ac := range models.Access {
			if rng.IntN(6) == 0 {
				a.Access = append(a.Access, ac.Slug)
			}
		}
		if day := models.DatedDay(o.Now.AddDate(0, 0, -(1+i%400)).Unix(), o.Now); day > 0 {
			a.Dated = day
		}
	}
}
