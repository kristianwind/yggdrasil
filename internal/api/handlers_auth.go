package api

import (
	"database/sql"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/kristianwind/yggdrasil/internal/auth"
	"github.com/kristianwind/yggdrasil/internal/rbac"
	"github.com/kristianwind/yggdrasil/internal/totp"
)

// simple in-memory rate limiter: max 5 attempts per IP per minute
var loginLimiter = &rateLimiter{counts: make(map[string][]time.Time)}

// dummyPwHash equalizes login timing: on an unknown username we still run the
// (deliberately slow) Argon2id verify against this fixed hash, so response time
// doesn't reveal whether the account exists. Computed once at startup.
var dummyPwHash = func() string {
	h, _ := auth.HashPassword("timing-equalizer-not-a-real-secret")
	return h
}()

type rateLimiter struct {
	mu        sync.Mutex
	counts    map[string][]time.Time
	lastSweep time.Time
}

func (rl *rateLimiter) allow(ip string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	window := now.Add(-time.Minute)
	// Periodically evict stale keys so a flood of spoofed X-Forwarded-For values
	// can't grow the map unbounded (memory DoS).
	if now.Sub(rl.lastSweep) > 2*time.Minute {
		for k, ts := range rl.counts {
			if len(ts) == 0 || ts[len(ts)-1].Before(window) {
				delete(rl.counts, k)
			}
		}
		rl.lastSweep = now
	}
	times := rl.counts[ip]

	// prune old entries
	valid := times[:0]
	for _, t := range times {
		if t.After(window) {
			valid = append(valid, t)
		}
	}
	if len(valid) >= 5 {
		rl.counts[ip] = valid
		return false
	}
	rl.counts[ip] = append(valid, now)
	return true
}

// loginAccountLock enforces a per-account lockout, independent of source IP, so
// brute force can't be sidestepped by rotating X-Forwarded-For: after 10 failed
// attempts within 15 minutes a username is locked for 15 minutes.
var loginAccountLock = &accountLocker{fails: make(map[string]*acctFail)}

type acctFail struct {
	count int
	first time.Time
	until time.Time
}

type accountLocker struct {
	mu        sync.Mutex
	fails     map[string]*acctFail
	lastSweep time.Time
}

func (a *accountLocker) locked(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.fails[key]
	return f != nil && !f.until.IsZero() && time.Now().Before(f.until)
}

func (a *accountLocker) fail(key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	// Evict expired entries periodically so a flood of distinct usernames (with a
	// spoofed source IP defeating the per-IP limiter) can't grow this map
	// unbounded — a memory-exhaustion DoS. Mirrors rateLimiter.allow.
	if now.Sub(a.lastSweep) > 5*time.Minute {
		for k, e := range a.fails {
			expired := e.until.IsZero() && now.Sub(e.first) > 15*time.Minute
			cleared := !e.until.IsZero() && now.After(e.until)
			if expired || cleared {
				delete(a.fails, k)
			}
		}
		a.lastSweep = now
	}
	f := a.fails[key]
	if f == nil || now.Sub(f.first) > 15*time.Minute {
		f = &acctFail{first: now}
		a.fails[key] = f
	}
	f.count++
	if f.count >= 10 {
		f.until = now.Add(15 * time.Minute)
	}
}

func (a *accountLocker) reset(key string) {
	a.mu.Lock()
	delete(a.fails, key)
	a.mu.Unlock()
}

// lockedUntil reports when a lock expires, or the zero time when the account is
// not locked. The admin view needs to say WHEN someone gets back in — "locked"
// on its own only prompts the next question.
func (a *accountLocker) lockedUntil(key string) time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.fails[key]
	if f == nil || f.until.IsZero() || time.Now().After(f.until) {
		return time.Time{}
	}
	return f.until
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	ip := r.RemoteAddr
	if !loginLimiter.allow(ip) {
		jsonError(w, "too many login attempts", http.StatusTooManyRequests)
		return
	}

	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Code     string `json:"code"` // TOTP, when 2FA is enabled
	}
	if err := decodeJSON(r, &req); err != nil {
		jsonError(w, "invalid request", http.StatusBadRequest)
		return
	}

	acctKey := strings.ToLower(strings.TrimSpace(req.Username))
	if loginAccountLock.locked(acctKey) {
		jsonError(w, "account temporarily locked due to repeated failed logins; try again later", http.StatusTooManyRequests)
		return
	}

	var userID, hash, role string
	var totpEnabled, tokenVer int
	var totpSecret sql.NullString
	err := s.db.QueryRow(
		"SELECT id, password_hash, role, totp_enabled, totp_secret, COALESCE(token_version,0) FROM users WHERE username=? AND disabled=0",
		req.Username,
	).Scan(&userID, &hash, &role, &totpEnabled, &totpSecret, &tokenVer)
	if err != nil {
		// Run the same slow verify on a dummy hash so an unknown username takes as
		// long as a wrong password — no timing oracle for account enumeration.
		auth.VerifyPassword(req.Password, dummyPwHash) //nolint:errcheck
		loginAccountLock.fail(acctKey)
		jsonError(w, "invalid credentials", http.StatusUnauthorized)
		return
	}

	ok, err := auth.VerifyPassword(req.Password, hash)
	if err != nil || !ok {
		loginAccountLock.fail(acctKey)
		jsonError(w, "invalid credentials", http.StatusUnauthorized)
		return
	}

	// Second factor, when enabled.
	if totpEnabled == 1 {
		if req.Code == "" {
			jsonError(w, "2fa_required", http.StatusUnauthorized)
			return
		}
		secret, derr := s.cipher.Decrypt(totpSecret.String)
		ctr, valid := totp.ValidateAt(secret, req.Code)
		if derr != nil || !valid {
			loginAccountLock.fail(acctKey)
			jsonError(w, "invalid 2FA code", http.StatusUnauthorized)
			return
		}
		// Replay protection: reject a code (or earlier step) already accepted, so an
		// observed code can't be reused within its ±1-step validity window.
		var lastCtr int64
		s.db.QueryRow("SELECT COALESCE(totp_last_counter,0) FROM users WHERE id=?", userID).Scan(&lastCtr)
		if int64(ctr) <= lastCtr {
			loginAccountLock.fail(acctKey)
			jsonError(w, "2FA code already used; wait for the next one", http.StatusUnauthorized)
			return
		}
		s.db.Exec("UPDATE users SET totp_last_counter=? WHERE id=?", int64(ctr), userID)
	}

	loginAccountLock.reset(acctKey) // successful auth clears the failure counter
	s.issueSession(w, r, userID, req.Username, role, tokenVer)
}

// issueSession mints a JWT for a fully-authenticated user, sets it as the
// session cookie, and writes the standard login JSON response. Shared by the
// password/2FA login and the passkey (WebAuthn) login.
func (s *Server) issueSession(w http.ResponseWriter, r *http.Request, userID, username, role string, tokenVer int) {
	token, err := auth.GenerateToken(userID, username, role, tokenVer, s.cfg.Auth.SecretKey, s.cfg.Auth.SessionTTL)
	if err != nil {
		jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "ygg_token",
		Value:    token,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Path:     "/",
		MaxAge:   s.cfg.Auth.SessionTTL * 3600,
		// Secure when this login arrived over HTTPS, so the cookie is never
		// offered to a plain-http request for the same name. Not unconditionally:
		// a panel on http://<lan-ip>:8080 would then never get its cookie back.
		Secure: requestIsHTTPS(r),
	})
	w.Header().Set("Cache-Control", "no-store")
	result := map[string]string{"username": username, "role": role}
	// Only the new web UI opts in. Existing API clients and cached builds
	// still expect a bearer token in the response.
	if r.Header.Get("X-Yggdrasil-Session") != "cookie" {
		result["token"] = token
	}
	jsonOK(w, result)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	// Bump the user's token_version so every JWT issued to them is revoked server-side
	// (logout is otherwise only cosmetic — the bearer token stays valid until expiry).
	// Demo visitors share one account and must only clear their own cookie.
	if c := claimsFromContext(r.Context()); !s.demoMode() && c != nil && c.UserID != "" {
		if _, err := s.db.ExecContext(r.Context(), "UPDATE users SET token_version = COALESCE(token_version,0)+1 WHERE id=?", c.UserID); err != nil {
			jsonError(w, "could not revoke session", http.StatusInternalServerError)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "ygg_token",
		Value:    "",
		MaxAge:   -1,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   requestIsHTTPS(r),
	})
	jsonOK(w, map[string]string{"status": "ok"})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	claims := claimsFromContext(r.Context())
	// Surface the caller's create-scopes so the create modal can offer the right
	// realms + runes: ServerCreate at global scope (any realm/rune), realm scope
	// (any rune in that realm), or gameskill scope (that rune in any realm).
	createGlobal := claims.Role == "admin"
	createRealms := []string{}
	createGameskills := []string{}
	for _, g := range s.loadGrants(r.Context(), claims.UserID) {
		hasCreate := false
		for _, p := range g.Perms {
			if p == rbac.ServerCreate {
				hasCreate = true
				break
			}
		}
		if !hasCreate {
			continue
		}
		switch g.ScopeType {
		case rbac.ScopeGlobal:
			createGlobal = true
		case rbac.ScopeRealm:
			createRealms = append(createRealms, g.ScopeID)
		case rbac.ScopeGameskill:
			createGameskills = append(createGameskills, g.ScopeID)
		}
	}
	jsonOK(w, map[string]interface{}{
		"id":       claims.UserID,
		"username": claims.Username,
		"role":     claims.Role,
		// Panel-wide, and delivered here rather than from the settings endpoint
		// because a delegate with server.control has to be asked too and cannot
		// read admin settings.
		"confirm_actions": s.confirmActionsEnabled(r.Context()),
		// Panel-wide too: what the panel is for shapes everyone's UI, and only an
		// admin can be asked to choose it.
		"panel_profile": s.panelProfile(r.Context()),
		"profile_guide": claims.Role == "admin" && s.profileGuidePending(r.Context()),
		"can_create":    createGlobal || len(createRealms) > 0 || len(createGameskills) > 0,
		"create": map[string]interface{}{
			"global":     createGlobal,
			"realms":     createRealms,
			"gameskills": createGameskills,
		},
	})
}
