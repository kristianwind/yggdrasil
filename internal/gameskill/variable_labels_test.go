package gameskill

import (
	"os"
	"strings"
	"testing"
)

func TestLabelMustNameAnOption(t *testing.T) {
	_, err := Parse([]byte(`gameskill:
  id: x
  name: X
  docker: { image: "nginx:latest", keep_entrypoint: true }
  variables:
    - key: MAP
      type: string
      options: [a, b]
      labels: { c: "Not an option" }
`))
	if err == nil || !strings.Contains(err.Error(), `label for "c"`) {
		t.Fatalf("want a label error, got %v", err)
	}
}

// Badlands and Frostline have to be on the list: the form offers only what the
// rune names, and the mission folder names are not something a player guesses.
func TestDayZOffersEveryOfficialMap(t *testing.T) {
	data, err := os.ReadFile("../../community-runes/games/dayz.yaml")
	if err != nil {
		t.Fatal(err)
	}
	gs, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	var mission *Variable
	for i := range gs.Variables {
		if gs.Variables[i].Key == "MISSION" {
			mission = &gs.Variables[i]
		}
	}
	if mission == nil {
		t.Fatal("no MISSION variable")
	}
	// A string, not a select: a modded mission folder must stay possible.
	if mission.Type != "string" {
		t.Errorf("MISSION type = %q, want string", mission.Type)
	}
	for opt, label := range map[string]string{
		"dayzOffline.chernarusplus": "Chernarus",
		"dayzOffline.enoch":         "Livonia",
		"dayzOffline.sakhal":        "Frostline",
		"dayzOffline.nasdara":       "Badlands",
	} {
		if !strings.Contains(mission.Labels[opt], label) {
			t.Errorf("option %s: label %q does not mention %s", opt, mission.Labels[opt], label)
		}
	}
}
