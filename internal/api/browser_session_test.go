package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kristianwind/yggdrasil/internal/config"
)

func TestLoginRequiresMatchingBrowserOrigin(t *testing.T) {
	s := testServer(t)
	s.cfg = &config.Config{}
	router := s.buildRouter()
	for _, path := range []string{"/api/auth/login", "/api/auth/passkey/login/begin", "/api/auth/passkey/login/finish"} {
		req := httptest.NewRequest(http.MethodPost, "https://panel.test"+path, nil)
		req.Header.Set("Origin", "https://elsewhere.test")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || len(rec.Result().Cookies()) != 0 {
			t.Errorf("%s returned %d, want 403 and no session", path, rec.Code)
		}
	}
}

func TestBrowserSessionAndLogout(t *testing.T) {
	for _, tc := range []struct {
		name         string
		demo, legacy bool
	}{
		{"browser", false, false}, {"demo", true, false}, {"API", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testServer(t)
			s.cfg = &config.Config{}
			s.cfg.Auth.SessionTTL = 1
			s.cfg.Auth.SecretKey = "test-only-session-signing-key"
			s.cfg.Server.DemoMode = tc.demo
			seedUserWithToken(t, s, "reader", "test-password", time.Now().Add(time.Hour))
			router := s.buildRouter()
			call := func(method, path, origin, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, "https://panel.test/api/auth/"+path, strings.NewReader(body))
				r.RemoteAddr = tc.name + ":1234"
				if origin != "" {
					r.Header.Set("Origin", origin)
				}
				if cookie != nil {
					r.AddCookie(cookie)
				}
				if !tc.legacy && path == "login" {
					r.Header.Set("X-Yggdrasil-Session", "cookie")
				}
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, r)
				return rec
			}
			origin := "https://panel.test"
			if tc.legacy {
				origin = ""
			}
			login := call("POST", "login", origin, `{"username":"reader","password":"test-password"}`, nil)
			cookies := login.Result().Cookies()
			if login.Code != 200 || len(cookies) != 1 || login.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("login returned %d, cookies %d", login.Code, len(cookies))
			}
			c := cookies[0]
			if c.Name != "ygg_token" || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.MaxAge <= 0 {
				t.Fatal("missing session cookie protections")
			}
			var result map[string]string
			if err := json.Unmarshal(login.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			token, ok := result["token"]
			if result["username"] != "reader" || ok != tc.legacy || (ok && token != c.Value) {
				t.Fatal("wrong session response for this client")
			}
			if rec := call("POST", "logout", "https://elsewhere.test", "", c); rec.Code != 403 || len(rec.Result().Cookies()) != 0 {
				t.Fatal("cross-origin sign out must be rejected")
			}
			if rec := call("GET", "me", "", "", c); rec.Code != 200 {
				t.Fatalf("cookie-only /me returned %d", rec.Code)
			}
			out := call("POST", "logout", origin, "", c)
			expired := out.Result().Cookies()
			if out.Code != 200 || len(expired) != 1 || expired[0].Name != c.Name || expired[0].MaxAge >= 0 || expired[0].Path != c.Path {
				t.Fatalf("logout returned %d and did not clear the session", out.Code)
			}
			want := 401
			if tc.demo {
				want = 200
			}
			if rec := call("GET", "me", "", "", c); rec.Code != want {
				t.Errorf("original session after logout returned %d, want %d", rec.Code, want)
			}
		})
	}
}
