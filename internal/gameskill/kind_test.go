package gameskill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEffectiveKind(t *testing.T) {
	cases := []struct {
		name string
		gs   Gameskill
		want string
	}{
		{"declared wins over signals", Gameskill{Kind: "app", Query: &Query{Type: "minecraft"}}, KindApp},
		{"query makes a game", Gameskill{Category: "Apps", Query: &Query{Type: "a2s"}}, KindGame},
		{"steam makes a game", Gameskill{Category: "Apps", Steam: &Steam{}}, KindGame},
		{"apps category", Gameskill{Category: "Apps"}, KindApp},
		{"databases category", Gameskill{Category: "Databases"}, KindDatabase},
		{"game named category", Gameskill{Category: "Terraria"}, KindGame},
		{"imported egg", Gameskill{Category: "Imported"}, KindGame},
	}
	for _, c := range cases {
		if got := c.gs.EffectiveKind(); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestKindRejectsUnknownValue(t *testing.T) {
	_, err := Parse([]byte(`gameskill:
  id: x
  name: X
  kind: website
  docker: { image: "nginx:latest", keep_entrypoint: true }
`))
	if err == nil || !strings.Contains(err.Error(), "kind") {
		t.Fatalf("want a kind error, got %v", err)
	}
}

// Every rune shipped in the repo lands where its folder says it belongs: a game
// rune must never be classified as an app (it would lose its player count on an
// apps panel) and an app must never read as a game.
func TestShippedRunesClassifyByFolder(t *testing.T) {
	root := filepath.Join("..", "..")
	want := map[string]string{
		"community-runes/apps":      KindApp,
		"community-runes/databases": KindDatabase,
		"community-runes/games":     KindGame,
	}
	builtin := map[string]string{
		"minecraft-java.yaml":    KindGame,
		"minecraft-bedrock.yaml": KindGame,
		"cloudflared.yaml":       KindApp,
		"uptime-kuma.yaml":       KindApp,
		"vaultwarden.yaml":       KindApp,
	}
	check := func(path, kind string) {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		gs, err := Parse(data)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if got := gs.EffectiveKind(); got != kind {
			t.Errorf("%s: kind %q, want %q", path, got, kind)
		}
	}
	for dir, kind := range want {
		files, _ := filepath.Glob(filepath.Join(root, dir, "*.yaml"))
		if len(files) == 0 {
			t.Fatalf("no runes in %s", dir)
		}
		for _, f := range files {
			check(f, kind)
		}
	}
	for f, kind := range builtin {
		check(filepath.Join(root, "builtin-runes", f), kind)
	}
}
