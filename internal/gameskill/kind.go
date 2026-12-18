package gameskill

import "strings"

// What a rune runs. The panel uses it to decide whether the game-only parts of
// the UI -- player counts, the roster, bans, Steam -- concern a server at all, so
// a WordPress site never shows "0 players online", whatever the panel profile.
const (
	KindGame     = "game"
	KindApp      = "app"
	KindDatabase = "database"
)

var validKinds = map[string]bool{KindGame: true, KindApp: true, KindDatabase: true}

// EffectiveKind is the rune's declared kind, or one derived from what it
// declares when it says nothing. Derivation, in order:
//
//   - anything a game server has and an app does not -- a player query, RCON,
//     SteamCMD, a roster, bans, anti-cheat, wipes -- makes it a game;
//   - the catalog's own categories: "Databases" is a database, "Apps" an app;
//   - anything else is a game. The catalog files every game rune under the
//     game's own name ("Factorio", "DayZ"), and an imported Pterodactyl egg is a
//     game server far more often than not.
//
// Declaring kind: in the YAML always wins, for the rune that guesses wrong.
func (gs *Gameskill) EffectiveKind() string {
	if gs == nil {
		return KindApp
	}
	if validKinds[gs.Kind] {
		return gs.Kind
	}
	if gs.Query != nil || gs.RCON != nil || gs.Steam != nil || gs.Players != nil ||
		gs.Bans != nil || gs.Anticheat != nil || gs.Wipe != nil {
		return KindGame
	}
	switch strings.ToLower(strings.TrimSpace(gs.Category)) {
	case "databases", "database":
		return KindDatabase
	case "apps", "app", "applications":
		return KindApp
	}
	return KindGame
}
