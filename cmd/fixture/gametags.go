package main

import (
	"fmt"
	"slices"
	"strings"
)

// gameTags is the games' tag vocabulary: the seventy most used tags of itch.io's
// own games catalog, with the totals itch.io reports for them (the same totals
// tags.json carries), then a long tail of smaller ones, as the real catalog has
// (715 tags). The order is the order of the totals.
//
// The shape is what the real dataset has and a flat fixture hides: each tag is
// read for about the same small number of games however large itch.io's total
// is (see tagCap), so a tag with 480,000 games and one with 20,000 both sit at
// the same count here, most games carry a single tag, and no tag comes near one
// percent of the games.
var gameTags = append(parseTotals(`no-ai:480811 2d:470715 singleplayer:421185 action:308797 pixel-art:249531
platformer:239684 adventure:236182 puzzle:230538 3d:211034 short:174404 other:142934 unity:137543
shooter:130747 simulation:124325 arcade:122776 horror:120883 retro:110511 casual:110331 survival:109018
indie:100488 strategy:94113 rpg:72463 atmospheric:68869 cute:66941 first-person:66761 visual-novel:62773
godot:60179 top-down:58354 fantasy:56480 educational:51325 interactive-fiction:50615 space:47065
funny:46179 multiplayer:42086 low-poly:36260 roguelike:35080 relaxing:35053 science-fiction:33583
racing:33384 story-rich:32490 fighting:31952 exploration:29709 narrative:27863 card-game:27132 cozy:27125
physics:26191 psychological-horror:26150 gmtkjam:26022 minimalist:25148 creepy:24735 mystery:24074
rhythm:23481 point-and-click:23452 fast-paced:22944 comedy:22520 endless:22455 dark:22232
top-down-shooter:22194 unreal-engine:21829 roguelite:20828 sports:20589 difficult:20391 high-score:20387
clicker:20023 8-bit:19900 local-multiplayer:19832 tower-defense:19249 bullet-hell:18218 colorful:18054
music:17976`), gameTagTail(600)...)

var gameTailWords = []string{"cozy-farm", "neon-noir", "time-loop", "dungeon-crawl", "paper-craft", "ghost-story", "mini-golf", "word-play", "train-sim", "tiny-town"}

// gameTagTail is n tags with totals falling from 16,000 to a few hundred, below
// the seventy.
func gameTagTail(n int) []gameTag {
	out := make([]gameTag, n)
	for i := range out {
		out[i] = gameTag{Slug: fmt.Sprintf("%s-%03d", gameTailWords[i%len(gameTailWords)], i), Total: int64(16000 - i*25)}
	}
	return out
}

type gameTag struct {
	Slug  string
	Total int64
}

func parseTotals(s string) []gameTag {
	var out []gameTag
	for _, f := range strings.Fields(s) {
		slug, n, _ := strings.Cut(f, ":")
		var total int64
		for _, c := range n {
			total = total*10 + int64(c-'0')
		}
		out = append(out, gameTag{slug, total})
	}
	return out
}

func gameTagTotals() map[string]int64 {
	m := make(map[string]int64, len(gameTags))
	for _, t := range gameTags {
		m[t.Slug] = t.Total
	}
	return m
}

// tagCap is how many games one tag may be read for, as a share of the games
// written: the crawl reads about 216 games per tag of 92,387, and the ordinary
// game carries 1.3 tags, so every tag ends at roughly the same count.
func tagCap(games int) int {
	return max(3, games*17/10/len(gameTags))
}

// gameTagSet draws a game's tags: three in a hundred have none, seventy have
// one, and the rest a few more, each tag taken only while it is under the cap.
func (g *generator) gameTagSet() []string {
	n := 1
	switch r := g.rng.IntN(100); {
	case r < 3:
		return nil
	case r < 73:
	case r < 93:
		n = 2
	case r < 98:
		n = 3
	default:
		n = 4
	}
	var out []string
	for len(out) < n {
		var got string
		for try := 0; try < 6; try++ {
			slug := gameTags[g.rng.IntN(len(gameTags))].Slug
			if g.used[slug] < g.cap && !slices.Contains(out, slug) {
				got = slug
				break
			}
		}
		if got == "" {
			break
		}
		g.used[got]++
		out = append(out, got)
	}
	slices.Sort(out)
	return out
}
