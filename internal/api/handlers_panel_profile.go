package api

import (
	"context"
	"net/http"

	"github.com/kristianwind/yggdrasil/internal/gameskill"
)

// Panel profile: what this panel is FOR, chosen once by an admin in a short
// guide. It only shapes the UI -- an apps panel drops the player counts, the ban
// list and the Steam settings it has no use for. It never changes a server, a
// rune or a setting, and the API answers the same whatever it says, so switching
// back is free and nothing is lost by choosing wrong.
//
// Separate from it, and stronger, is the rune's own kind (gameskill.EffectiveKind):
// a WordPress site shows no player count on a hybrid panel either.
const (
	profileApps   = "apps"
	profileGaming = "gaming"
	profileHybrid = "hybrid"
)

var validProfiles = map[string]bool{profileApps: true, profileGaming: true, profileHybrid: true}

// panelProfile is the profile the UI should follow. Unset reads as hybrid --
// everything shown, which is exactly what every panel did before profiles
// existed, so an update changes nothing until an admin chooses.
func (s *Server) panelProfile(ctx context.Context) string {
	if p := s.getSetting(ctx, "panel_profile"); validProfiles[p] {
		return p
	}
	return profileHybrid
}

// profileGuidePending: the guide opens for an admin until a profile is chosen
// or the guide is hidden for good. "Hide for good" is a panel-wide decision
// (stored, not per browser), and Settings can always open the guide again.
func (s *Server) profileGuidePending(ctx context.Context) bool {
	return !validProfiles[s.getSetting(ctx, "panel_profile")] &&
		s.getSetting(ctx, "profile_guide_dismissed") != "1"
}

// runeKinds maps every installed rune id to its effective kind. The rows are
// read to the end before anything is parsed, so no other query runs while the
// cursor is open (the single-connection pool deadlocks otherwise).
func (s *Server) runeKinds(ctx context.Context) map[string]string {
	type row struct{ id, blob string }
	var all []row
	rows, err := s.db.QueryContext(ctx, "SELECT id, yaml_blob FROM gameskills")
	if err != nil {
		return map[string]string{}
	}
	for rows.Next() {
		var x row
		if rows.Scan(&x.id, &x.blob) == nil {
			all = append(all, x)
		}
	}
	rows.Close()
	out := make(map[string]string, len(all))
	for _, x := range all {
		if gs, err := gameskill.Parse([]byte(x.blob)); err == nil {
			out[x.id] = gs.EffectiveKind()
		}
	}
	return out
}

// serverKindCounts counts the panel's servers by their rune's kind.
func (s *Server) serverKindCounts(ctx context.Context) map[string]int {
	var ids []string
	rows, err := s.db.QueryContext(ctx, "SELECT gameskill_id FROM servers")
	if err == nil {
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				ids = append(ids, id)
			}
		}
		rows.Close()
	}
	kinds := s.runeKinds(ctx)
	counts := map[string]int{gameskill.KindGame: 0, gameskill.KindApp: 0, gameskill.KindDatabase: 0}
	for _, id := range ids {
		k, ok := kinds[id]
		if !ok {
			k = gameskill.KindApp // a server whose rune is gone: nothing game-like left to show
		}
		counts[k]++
	}
	return counts
}

// suggestProfile proposes a profile from what the panel already runs. An empty
// panel gets no suggestion: there is nothing to go on, and a guess would only
// look like knowledge.
func suggestProfile(counts map[string]int) string {
	games := counts[gameskill.KindGame]
	apps := counts[gameskill.KindApp] + counts[gameskill.KindDatabase]
	switch {
	case games > 0 && apps > 0:
		return profileHybrid
	case games > 0:
		return profileGaming
	case apps > 0:
		return profileApps
	}
	return ""
}

func (s *Server) handleGetPanelProfile(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	counts := s.serverKindCounts(ctx)
	jsonOK(w, map[string]any{
		"profile":         s.panelProfile(ctx),
		"chosen":          validProfiles[s.getSetting(ctx, "panel_profile")],
		"guide_dismissed": s.getSetting(ctx, "profile_guide_dismissed") == "1",
		"guide_pending":   s.profileGuidePending(ctx),
		"suggested":       suggestProfile(counts),
		"counts":          counts,
	})
}

// handleSetPanelProfile sets the profile and/or hides the guide for good.
// Choosing a profile closes the guide by itself -- the question is answered.
// Hiding it without choosing keeps today's everything-shown UI.
func (s *Server) handleSetPanelProfile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Profile        *string `json:"profile"`
		GuideDismissed *bool   `json:"guide_dismissed"`
	}
	if err := decodeJSON(r, &req); err != nil {
		jsonError(w, "invalid request", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	if req.Profile != nil {
		if !validProfiles[*req.Profile] {
			jsonError(w, "profile must be apps, gaming or hybrid", http.StatusBadRequest)
			return
		}
		s.setSetting(ctx, "panel_profile", *req.Profile)
		s.auditLog(r, "settings.panel_profile", "panel_profile", map[string]any{"profile": *req.Profile})
	}
	if req.GuideDismissed != nil {
		s.setSetting(ctx, "profile_guide_dismissed", boolStr(*req.GuideDismissed))
		s.auditLog(r, "settings.profile_guide", "panel_profile", map[string]any{"dismissed": *req.GuideDismissed})
	}
	s.handleGetPanelProfile(w, r)
}
