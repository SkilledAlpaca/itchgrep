package templates

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// tagNames holds the tags whose readable name is not the slug with its hyphens
// turned into spaces and its first letter capitalized: acronyms, brand
// spellings, digits, and compounds that read better hyphenated.
var tagNames = map[string]string{
	"1-bit": "1-bit", "16-bit": "16-bit", "8-bit": "8-bit",
	"2d": "2D", "3d": "3D",
	"action-adventure": "Action-adventure", "action-rpg": "Action RPG",
	"ai-generated": "AI-generated", "artgame": "Art game",
	"cc0": "CC0", "dnd": "D&D", "drm-free": "DRM-free",
	"dungeons-and-dragons": "Dungeons & Dragons",
	"fbx":                  "FBX", "first-person": "First-person", "fps": "FPS",
	"game-ready": "Game-ready", "gameboy": "Game Boy", "gamemaker": "GameMaker",
	"glb": "GLB", "gui": "GUI", "hand-drawn": "Hand-drawn", "hand-painted": "Hand-painted",
	"hud": "HUD", "jrpg": "JRPG", "lgbt": "LGBT", "lo-fi": "Lo-fi", "low-poly": "Low-poly",
	"mmorpg": "MMORPG", "nes": "NES", "no-ai": "No AI", "npc": "NPC",
	"pbr": "PBR", "png": "PNG", "post-apocalyptic": "Post-apocalyptic",
	"ps1": "PS1", "psx": "PSX", "renpy": "Ren’Py", "royalty-free": "Royalty-free",
	"rpg": "RPG", "rpg-maker-mv": "RPG Maker MV", "rpg-maker-mz": "RPG Maker MZ",
	"rpgmaker": "RPG Maker", "sci-fi": "Sci-fi", "science-fiction": "Science fiction",
	"sfx": "SFX", "shoot-em-up": "Shoot ’em up", "side-scroller": "Side-scroller",
	"singleplayer": "Single-player", "sourcecode": "Source code", "spritesheet": "Sprite sheet",
	"svg": "SVG", "top-down": "Top-down", "ttrpg": "TTRPG", "ui": "UI",
	"unreal-engine": "Unreal Engine", "user-interface": "User interface",
	"vfx": "VFX", "vrchat": "VRChat", "vtt": "VTT", "vtuber": "VTuber", "wav": "WAV",
	"25d": "2.5D", "3ds": "3DS", "souls-like": "Soulslike", "soulslike": "Soulslike",
	"gltf": "glTF", "html5": "HTML5", "ios": "iOS", "pc-98": "PC-98", "ms-dos": "MS-DOS",
	"gbstudio": "GB Studio", "gbjam": "GBJAM", "pico-8": "PICO-8", "love2d": "Love2D",
	"rpg-maker-vx-ace": "RPG Maker VX Ace", "sega-32x": "Sega 32X", "nintendo64": "Nintendo 64",
	"7dfps": "7DFPS", "ai-assisted": "AI-assisted", "4x": "4X", "urp": "URP", "fnaf": "FNAF", "osr": "OSR", "pvp": "PvP",
	"mp3": "MP3", "ogg": "OGG", "ttf": "TTF", "obj": "OBJ", "midi": "MIDI", "ascii": "ASCII",
	"roll20": "Roll20",
}

// tagAcronyms are the words of a tag that are written in capitals wherever
// they appear in its slug: "tactical-rpg" is "Tactical RPG", "3d-platformer" is
// "3D platformer". tagNames above overrides a whole slug.
var tagAcronyms = map[string]string{
	"2d": "2D", "3d": "3D", "ai": "AI", "vr": "VR", "hd": "HD", "ui": "UI", "gui": "GUI",
	"nsfw": "NSFW", "gba": "GBA", "gbc": "GBC", "nds": "NDS", "3ds": "3DS", "rpg": "RPG",
	"jrpg": "JRPG", "crpg": "CRPG", "srpg": "SRPG", "mmo": "MMO", "mmorpg": "MMORPG",
	"fps": "FPS", "nes": "NES", "snes": "SNES", "psp": "PSP", "ps1": "PS1", "ps2": "PS2",
	"ps3": "PS3", "psx": "PSX", "pc": "PC", "vn": "VN", "moba": "MOBA", "hud": "HUD",
	"npc": "NPC", "lgbt": "LGBT", "lgbtq": "LGBTQ", "lgbtqia": "LGBTQIA", "dos": "DOS",
	"fmv": "FMV", "vhs": "VHS", "crt": "CRT", "lcd": "LCD", "tcg": "TCG", "ccg": "CCG",
	"tv": "TV", "cpu": "CPU", "sdk": "SDK", "ide": "IDE", "cli": "CLI", "dlc": "DLC",
	"usa": "USA", "os": "OS", "sfx": "SFX", "vfx": "VFX", "pbr": "PBR",
	"mz": "MZ", "mv": "MV", "vx": "VX", "rom": "ROM",
}

// TagName is the readable name of a tag, for people: "pixel-art" is "Pixel
// art" and "no-ai" is "No AI". URLs, stored data, and the search keep the
// slug; this is only what the page says. One function owns the wording, so the
// tag list, the removable "Showing" entries, the live announcements, and the
// "#" search all agree on what a tag is called.
func TagName(slug string) string {
	if name, ok := tagNames[slug]; ok {
		return name
	}
	words := strings.Split(slug, "-")
	for i, w := range words {
		if a, ok := tagAcronyms[w]; ok {
			words[i] = a
		}
	}
	if strings.HasPrefix(slug, "ludum-dare-") {
		words[0], words[1] = "Ludum", "Dare"
	}
	if strings.HasPrefix(slug, "rpg-maker-") {
		words[1] = "Maker"
	}
	spaced := strings.Join(words, " ")
	r, size := utf8.DecodeRuneInString(spaced)
	if size == 0 || r == utf8.RuneError {
		return spaced
	}
	return string(unicode.ToUpper(r)) + spaced[size:]
}

// TagKey reduces a name or a slug to what the "#" search compares: lowercase
// letters and digits only, so spaces, hyphens, apostrophes, and case do not
// matter ("Low-poly", "low poly" and "lowpoly" are one key).
func TagKey(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// shortCount is a tag's count in the few characters a list column has: "850",
// "32K", "1.2M". The exact figure goes in the title and the screen-reader text.
func shortCount(n int64) string {
	switch {
	case n < 1000:
		return fmt.Sprintf("%d", n)
	case n < 999_500:
		return fmt.Sprintf("%dK", (n+500)/1000)
	default:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	}
}
