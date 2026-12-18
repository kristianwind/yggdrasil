package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/kristianwind/yggdrasil/internal/auth"
)

func addServer(t *testing.T, s *Server, name, rune string) string {
	t.Helper()
	id := uuid.New().String()
	if _, err := s.db.Exec(
		`INSERT INTO servers (id, name, gameskill_id, status, data_dir, installed, install_status)
		 VALUES (?,?,?,'running','/tmp/x',1,'done')`, id, name, rune); err != nil {
		t.Fatalf("seed %s: %v", name, err)
	}
	return id
}



func profileCall(t *testing.T, s *Server, method, body string) map[string]any {
	t.Helper()
	r := httptest.NewRequest(method, "/api/settings/panel-profile", strings.NewReader(body))
	r = r.WithContext(context.WithValue(r.Context(), claimsKey,
		&auth.Claims{UserID: "a1", Username: "admin", Role: "admin"}))
	w := httptest.NewRecorder()
	if method == "GET" {
		s.handleGetPanelProfile(w, r)
	} else {
		s.handleSetPanelProfile(w, r)
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v (%d %s)", err, w.Code, w.Body.String())
	}
	if w.Code != 200 {
		out["_code"] = float64(w.Code)
	}
	return out
}

// An update must change nothing on its own: until an admin chooses, the profile
// reads as hybrid (everything shown) and the guide is waiting.
func TestPanelProfileDefaultsToHybridWithGuidePending(t *testing.T) {
	s := testServer(t)
	out := profileCall(t, s, "GET", "")
	if out["profile"] != "hybrid" || out["chosen"] != false || out["guide_pending"] != true {
		t.Fatalf("fresh panel: %v", out)
	}
	if out["suggested"] != "" {
		t.Errorf("an empty panel should get no suggestion, got %v", out["suggested"])
	}
}

func TestChoosingAProfileClosesTheGuide(t *testing.T) {
	s := testServer(t)
	out := profileCall(t, s, "PUT", `{"profile":"apps"}`)
	if out["profile"] != "apps" || out["chosen"] != true || out["guide_pending"] != false {
		t.Fatalf("after choosing apps: %v", out)
	}
	if bad := profileCall(t, s, "PUT", `{"profile":"website"}`); bad["_code"] != float64(400) {
		t.Errorf("an unknown profile must be refused: %v", bad)
	}
	if got := s.panelProfile(context.Background()); got != "apps" {
		t.Errorf("a refused value changed the profile to %q", got)
	}
}

// Hidden for good is a stored decision; re-opening it from Settings undoes it.
func TestGuideCanBeHiddenForGoodAndReopened(t *testing.T) {
	s := testServer(t)
	out := profileCall(t, s, "PUT", `{"guide_dismissed":true}`)
	if out["guide_pending"] != false || out["profile"] != "hybrid" || out["chosen"] != false {
		t.Fatalf("after hiding: %v", out)
	}
	out = profileCall(t, s, "PUT", `{"guide_dismissed":false}`)
	if out["guide_pending"] != true {
		t.Fatalf("after re-opening: %v", out)
	}
}

func TestProfileSuggestionFollowsWhatThePanelRuns(t *testing.T) {
	s := testServer(t)
	seedRune(t, s, "minecraft-java", "../../builtin-runes/minecraft-java.yaml")
	seedRune(t, s, "uptime-kuma", "../../builtin-runes/uptime-kuma.yaml")

	addServer(t, s, "kuma", "uptime-kuma")
	if got := profileCall(t, s, "GET", "")["suggested"]; got != "apps" {
		t.Errorf("apps only: suggested %v", got)
	}
	addServer(t, s, "survival", "minecraft-java")
	if got := profileCall(t, s, "GET", "")["suggested"]; got != "hybrid" {
		t.Errorf("apps + games: suggested %v", got)
	}
}

// A WordPress site is not under "Who's online", on any profile: an app has no
// players, and "no query" next to it read as a broken game server.
func TestWhosOnlineLeavesOutApps(t *testing.T) {
	s := testServer(t)
	seedRune(t, s, "minecraft-java", "../../builtin-runes/minecraft-java.yaml")
	seedRune(t, s, "uptime-kuma", "../../builtin-runes/uptime-kuma.yaml")
	addServer(t, s, "survival", "minecraft-java")
	addServer(t, s, "kuma", "uptime-kuma")

	admin := &auth.Claims{UserID: "a1", Username: "admin", Role: "admin"}
	r := httptest.NewRequest("GET", "/api/fleet/players", nil)
	r = r.WithContext(context.WithValue(r.Context(), claimsKey, admin))
	w := httptest.NewRecorder()
	s.handleFleetPlayers(w, r)
	body := w.Body.String()
	if !strings.Contains(body, "survival") || strings.Contains(body, "kuma") {
		t.Errorf("roster should hold the game server only:\n%s", body)
	}

	w = httptest.NewRecorder()
	r = httptest.NewRequest("GET", "/api/fleet/summary", nil)
	r = r.WithContext(context.WithValue(r.Context(), claimsKey, admin))
	s.handleFleetSummary(w, r)
	var sum map[string]any
	json.Unmarshal(w.Body.Bytes(), &sum)
	if sum["servers"] != float64(2) || sum["game_servers"] != float64(1) {
		t.Errorf("summary: %v", sum)
	}
}
