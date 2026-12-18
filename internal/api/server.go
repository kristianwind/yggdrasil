package api

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/kristianwind/yggdrasil/internal/auth"
	"github.com/kristianwind/yggdrasil/internal/backup"
	"github.com/kristianwind/yggdrasil/internal/config"
	"github.com/kristianwind/yggdrasil/internal/crypto"
	"github.com/kristianwind/yggdrasil/internal/docker"
	"github.com/kristianwind/yggdrasil/internal/docskb"
)

type Server struct {
	// rcloneRun replaces the Docker-backed rclone runner in tests.
	rcloneRun backup.RcloneRunner
	cfg       *config.Config
	db        *sql.DB
	docker    *docker.Client
	health    *healthState  // HTTP health-check strikes; see health_check.go
	transfers *transferJobs // in-flight panel-to-panel pulls; see handlers_transfer_jobs.go
	router    *chi.Mux
	webFS     fs.FS
	docsKB    *docskb.KB   // embedded user docs, retrieval-grounding for the Kvasir chat
	install   *progressHub // live install/build output, keyed by server id
	// One rune-wide restart sweep at a time, so a double-click can't recreate the
	// same eight containers twice over.
	runeRestarts *runeRestartState
	// One-shot nonces for the OAuth consent form; see oauth.go.
	consent consentNonces
	// In-flight chunked file uploads, keyed by upload id; see handlers_files.go.
	// A value, not a pointer: the zero value is usable and the map inside it is
	// created on first use.
	uploads  uploadTracker
	osUpd    osUpdateCache // host OS update status, refreshed on a TTL
	phpCheck phpCheckState // the PHP versions on the host and in servers, and how supported they are

	revive reviveState // clean exits started again by the reconciler; see revive.go

	// booting is true while startAutostartServers is still bringing the fleet
	// back, until bootDeadline at the latest. See reconcileStatuses.
	booting      atomic.Bool
	bootDeadline time.Time

	pubCount   *publicCount // cached public install count (unauthenticated endpoint)
	pubCountAt time.Time
	pubCountMu sync.Mutex
	cipher     *crypto.Cipher
	sched      *schedulerState
	viol       *violationWatcher
	wd         *watchdogState // auto-heal: per-server query health streaks + cooldowns
	startWD    *startState    // start-failure detection: per-server failed-start streaks
	alarms     *alarmState    // per-server CPU/memory threshold alarms
	version    string         // build version (set via SetVersion)
	bot        *discordBot    // two-way Discord control bot (nil when no token configured)
	botMu      sync.Mutex
	kvasir     *kvasirState  // proactive AI monitoring: per-server auto-action rate limiting
	anomalies  *anomalyState // player/traffic anomaly baselines + cooldowns

	extIP   string // cached external IP (detectPublicAddr)
	extIPAt time.Time
	extIPMu sync.Mutex

	latestVer string // cached latest GitHub release tag
	latestAt  time.Time
	latestMu  sync.Mutex

	statusCache   []byte // cached public /api/status JSON (short TTL; it's an unauthenticated endpoint)
	statusCacheAt time.Time
	statusMu      sync.Mutex
}

// SetVersion records the build version so it can be surfaced in the UI.
func (s *Server) SetVersion(v string) { s.version = v }

func New(cfg *config.Config, db *sql.DB, dc *docker.Client, webFS embed.FS, docsFS fs.FS) *Server {
	subFS, _ := fs.Sub(webFS, "web/dist")
	// Fail closed: a bad/empty secret key means credentials can't be safely encrypted,
	// so refuse to start rather than silently run with a known/weak key.
	cipher, err := crypto.New(cfg.Auth.SecretKey)
	if err != nil {
		panic("yggdrasil: " + err.Error())
	}

	s := &Server{
		cfg:          cfg,
		db:           db,
		docker:       dc,
		webFS:        subFS,
		install:      newProgressHub(),
		runeRestarts: newRuneRestartState(),
		cipher:       cipher,
		wd:           newWatchdogState(),
		kvasir:       newKvasirState(),
		docsKB:       docskb.Load(docsFS),
		anomalies:    newAnomalyState(),
		startWD:      newStartState(),
		alarms:       newAlarmState(),
		phpCheck:     phpCheckState{probed: map[string]string{}},
	}
	s.router = s.buildRouter()
	s.StartScheduler()
	s.viol = newViolationWatcher(s)
	s.viol.Start()
	s.startDiskMonitor()
	s.startImageBloatMonitor()
	s.health = newHealthState()
	s.transfers = newTransferJobs()
	s.startStatusReconciler()
	s.startHealthChecks()
	// Before anything starts a container, so no start reads a value this is
	// rewriting. It is quick: one pass over the servers table.
	s.encryptStoredSecrets(context.Background())
	s.booting.Store(true)
	s.bootDeadline = time.Now().Add(autostartGrace)
	go s.startAutostartServers()
	go s.autoUpdateLoop()
	s.startOpsDigestLoop()
	s.startMetricsSampler()
	s.startBeaconLoop()
	s.startDiscordStatusLoop()
	go s.startDiscordBot()
	s.startBackupVerifyLoop()
	s.startDiskAlarmLoop()
	s.startWatcherLoop()
	s.startAnomalyLoop()
	s.startStillDownLoop()
	s.startPanelBackupLoop()
	s.startDataAccessLoop()
	s.startPHPCheckLoop()
	s.startBlockExpiryLoop()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.router.ServeHTTP(w, r)
}

// accessLogger is a request logger that redacts sensitive query parameters
// (notably the WebSocket handshake ?token=<JWT>) so session tokens and API
// tokens never land in stdout/journald. It replaces chi's middleware.Logger,
// which logs the full raw RequestURI.
func accessLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		start := time.Now()
		defer func() {
			log.Printf("%s %s from %s -> %d %dB in %s",
				r.Method, redactURI(r.URL), r.RemoteAddr, ww.Status(), ww.BytesWritten(), time.Since(start))
		}()
		next.ServeHTTP(ww, r)
	})
}

// redactURI renders a URL for logging with sensitive query params masked. The
// original request URL is untouched (Query() returns a copy), so token
// extraction in the handler still sees the real value.
func redactURI(u *url.URL) string {
	if u.RawQuery == "" {
		return u.Path
	}
	q := u.Query()
	for _, k := range []string{"token", "access_token", "api_key"} {
		if q.Has(k) {
			q.Set(k, "REDACTED")
		}
	}
	return u.Path + "?" + q.Encode()
}

func (s *Server) buildRouter() *chi.Mux {
	r := chi.NewRouter()

	r.Use(clientIP)
	r.Use(accessLogger)
	r.Use(middleware.Recoverer)
	// NOTE: no global request timeout — WebSocket streams (console/logs/install)
	// are long-lived, and container operations (image pulls, server start) can
	// exceed a minute. A blanket timeout dropped those connections ("Failed to
	// fetch" on the client). Individual operations use their own contexts.
	// The UI is served same-origin from this binary, so cross-origin credentialed
	// access is never needed. Allow tokenless cross-origin API use (Bearer header,
	// not a CORS "credential") but never reflect cookies cross-origin.
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   []string{"*"},
		AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "X-CSRF-Token"},
		AllowCredentials: false,
	}))
	r.Use(s.secureHeaders)
	r.Use(noIndexHeader)
	// Demo mode, if on, refuses every state-changing request. Mounted here so it
	// covers every route rather than each group remembering to opt in.
	r.Use(s.demoGuard)

	// Public routes
	// Login can replace an existing session even before we have claims.
	r.Group(func(r chi.Router) {
		r.Use(checkBrowserOrigin)
		r.Post("/api/auth/login", s.handleLogin)
		r.Post("/api/auth/forgot", s.handleForgotPassword)
		r.Post("/api/auth/reset", s.handleResetPassword)
		r.Post("/api/auth/passkey/login/begin", s.handleWALoginBegin)
		r.Post("/api/auth/passkey/login/finish", s.handleWALoginFinish)
	})
	r.Get("/api/version", s.handleVersion)
	// Public status page (opt-in; 404s when the master switch is off).
	r.Get("/api/status", s.handlePublicStatus)
	r.Get("/status", s.handleStatusPage)
	r.Get("/status.js", s.handleStatusPageJS)
	// Beacon receiver (public; 404s unless this instance is the collector).
	r.Post("/api/beacon", s.handleBeaconPing)
	// Public install count for the website (404s unless a collector opted in).
	r.Get("/api/beacon/count", s.handlePublicBeaconCount)

	// MCP connector: the discovery documents and the whole OAuth flow have to be
	// reachable before any token exists, so they sit outside authMiddleware. The
	// MCP endpoint itself is authenticated (below) — these only describe it and
	// hand out tokens for it. The path-suffixed forms are what MCP clients
	// actually request when the resource has a path (RFC 9728 §3.1).
	r.Get("/.well-known/oauth-protected-resource", s.handleOAuthProtectedResource)
	r.Get("/.well-known/oauth-protected-resource/api/mcp", s.handleOAuthProtectedResource)
	r.Get("/.well-known/oauth-authorization-server", s.handleOAuthServerMetadata)
	r.Get("/.well-known/oauth-authorization-server/api/mcp", s.handleOAuthServerMetadata)
	r.Post("/oauth/register", s.handleOAuthRegister)
	r.Get("/oauth/authorize", s.handleAuthorize)
	r.Post("/oauth/authorize", s.handleAuthorizeSubmit)
	r.Post("/oauth/token", s.handleToken)

	// Authenticated routes
	r.Group(func(r chi.Router) {
		r.Use(s.authMiddleware)
		r.Post("/api/auth/logout", s.handleLogout)
		r.Get("/api/auth/me", s.handleMe)

		// Two-factor auth (TOTP)
		r.Get("/api/auth/2fa", s.handle2FAStatus)
		r.Post("/api/auth/2fa/setup", s.handle2FASetup)
		r.Post("/api/auth/2fa/enable", s.handle2FAEnable)
		r.Post("/api/auth/2fa/disable", s.handle2FADisable)

		// Passkeys (WebAuthn) — register/manage under the user's own account.
		r.Get("/api/auth/passkey/credentials", s.handleWAList)
		r.Post("/api/auth/passkey/register/begin", s.handleWARegisterBegin)
		r.Post("/api/auth/passkey/register/finish", s.handleWARegisterFinish)
		r.Put("/api/auth/passkey/credentials/{id}", s.handleWARename)
		r.Delete("/api/auth/passkey/credentials/{id}", s.handleWADelete)

		// Gameskills (Runes)
		r.Get("/api/gameskills", s.handleListGameskills)
		r.Get("/api/mods/icon", s.handleModIcon) // proxies Modrinth icons under the strict CSP
		// Rune (gameskill) management is admin-only: a rune fully controls the Docker
		// runtime (image, command, user, capabilities, devices, mounts), so letting a
		// non-admin upload/import/delete one is a privilege-escalation path.
		r.Post("/api/gameskills", s.requireAdmin(s.handleUploadGameskill))
		r.Post("/api/gameskills/import-compose", s.requireAdmin(s.handleComposeImport))
		r.Post("/api/gameskills/import-egg", s.requireAdmin(s.handleImportEgg))
		r.Post("/api/gameskills/import-xml", s.requireAdmin(s.handleImportXML))
		r.Get("/api/gameskills/github", s.requireAdmin(s.handleGithubRunes))
		r.Get("/api/gameskills/updates", s.requireAdmin(s.handleRuneUpdates))
		r.Post("/api/gameskills/install-from-github", s.requireAdmin(s.handleInstallGithubRune))
		r.Get("/api/rune-repos", s.requireAdmin(s.handleListRuneRepos))
		r.Post("/api/rune-repos", s.requireAdmin(s.handleCreateRuneRepo))
		r.Put("/api/rune-repos/{id}", s.requireAdmin(s.handleUpdateRuneRepo))
		r.Delete("/api/rune-repos/{id}", s.requireAdmin(s.handleDeleteRuneRepo))
		r.Get("/api/gameskills/{id}", s.handleGetGameskill)
		r.Delete("/api/gameskills/{id}", s.requireAdmin(s.handleDeleteGameskill))
		// A rune change only reaches a running server when its container is recreated.
		r.Get("/api/gameskills/{id}/servers", s.requireAdmin(s.handleRuneServers))
		r.Post("/api/gameskills/{id}/restart-servers", s.requireAdmin(s.handleRestartRuneServers))

		// API tokens (for automation)
		r.Get("/api/tokens", s.handleListTokens)
		r.Post("/api/tokens", s.handleCreateToken)
		r.Delete("/api/tokens/{id}", s.handleDeleteToken)

		// Servers
		r.Get("/api/servers", s.handleListServers)
		r.Post("/api/servers", s.handleCreateServer)
		r.Get("/api/servers/{id}", s.handleGetServer)
		r.Put("/api/servers/{id}", s.handleUpdateServer)
		r.Delete("/api/servers/{id}", s.handleDeleteServer)
		r.Post("/api/servers/{id}/clone", s.handleCloneServer)
		r.Get("/api/servers/{id}/export", s.handleServerExport)
		r.Post("/api/servers/import", s.handleServerImport)
		// Backing up the panel itself. Admin-only throughout: the settings hold a
		// passphrase that protects the panel's own encryption key, and running one
		// writes that key (encrypted) to a backup target.
		r.Get("/api/panel/backup", s.requireAdmin(s.handleGetPanelBackupSettings))
		r.Put("/api/panel/backup", s.requireAdmin(s.handleSetPanelBackupSettings))
		r.Post("/api/panel/backup/run", s.requireAdmin(s.handleRunPanelBackup))
		r.Get("/api/panel/backup/history", s.requireAdmin(s.handleListPanelBackups))
		r.Get("/api/panel/export", s.requireAdmin(s.handlePanelExport))
		r.Post("/api/panel/import", s.requireAdmin(s.handlePanelImport))
		// Pull a server straight from another panel — see handlers_panel_pull.go
		// for why an upload can't work behind a tunnel.
		// Saved panel-to-panel connections. Admin-only: the token is a credential
		// on another panel, even when scoped to transfers.
		// One list across this panel and every linked one.
		r.Get("/api/panel/transfers/{id}", s.requireAdmin(s.handleTransferJob))
		r.Get("/api/panel/transfers/{id}/log", s.requireAdmin(s.handleTransferLog)) // WebSocket
		r.Get("/api/panel/fleet", s.requireAdmin(s.handleFleetPanels))
		r.Post("/api/panel/fleet/{id}/servers/{serverID}/{action}", s.requireAdmin(s.handleFleetAction))
		r.Get("/api/panel/remotes", s.requireAdmin(s.handleListRemotePanels))
		r.Post("/api/panel/remotes", s.requireAdmin(s.handleSaveRemotePanel))
		r.Delete("/api/panel/remotes/{id}", s.requireAdmin(s.handleDeleteRemotePanel))
		r.Post("/api/panel/remote/servers", s.requireAdmin(s.handleRemoteServers))
		r.Post("/api/panel/remote/import", s.requireAdmin(s.handleRemoteImport))
		r.Get("/api/migration/export", s.requireAdmin(s.handleMigrationExport))
		r.Post("/api/migration/import", s.requireAdmin(s.handleMigrationImport))
		r.Post("/api/servers/{id}/install", s.handleInstallServer)
		r.Get("/api/servers/{id}/import-data", s.handleImportInfo)
		r.Post("/api/servers/{id}/import-data", s.handleImportData)
		r.Get("/api/servers/{id}/app-update", s.handleAppUpdateInfo)
		r.Post("/api/servers/{id}/app-update", s.handleAppUpdate)
		r.Get("/api/servers/{id}/install/log", s.handleInstallLog) // WebSocket
		r.Get("/api/servers/{id}/install/log/export", s.handleExportInstallLog)
		r.Post("/api/servers/{id}/start", s.handleStartServer)
		r.Post("/api/servers/{id}/stop", s.handleStopServer)
		r.Post("/api/servers/{id}/restart", s.handleRestartServer)
		// Hostname handover between panels: the source releases, the target claims.
		r.Post("/api/servers/{id}/release-domains", s.requireAdmin(s.handleReleaseDomains))
		r.Post("/api/servers/{id}/takeover-domains", s.requireAdmin(s.handleTakeoverDomains))
		r.Post("/api/servers/{id}/safe-restart", s.handleSafeRestart)
		r.Get("/api/servers/{id}/auto-restart", s.handleGetAutoRestart)
		r.Put("/api/servers/{id}/auto-restart", s.handleSetAutoRestart)
		r.Put("/api/servers/{id}/watchdog", s.handleSetWatchdog)
		r.Put("/api/servers/{id}/ports", s.requireAdmin(s.handleUpdateServerPorts))
		r.Get("/api/servers/{id}/routes", s.handleListServerRoutes)
		r.Post("/api/servers/{id}/routes", s.requireAdmin(s.handleAddServerRoute))
		r.Delete("/api/servers/{id}/routes/{routeID}", s.requireAdmin(s.handleDeleteServerRoute))
		r.Post("/api/servers/{id}/wipe", s.handleWipeServer)
		r.Get("/api/servers/{id}/stats", s.handleServerStats)
		r.Get("/api/servers/{id}/metrics", s.handleServerMetrics)
		r.Get("/api/servers/{id}/activity", s.handleServerActivity)
		r.Get("/api/servers/{id}/crashes", s.handleServerCrashes)
		r.Delete("/api/servers/{id}/crashes", s.handleClearServerCrashes)
		r.Get("/api/crashes/summary", s.handleCrashesSummary)
		r.Get("/api/servers/{id}/kvasir-events", s.handleServerKvasirEvents)
		r.Delete("/api/servers/{id}/kvasir-events", s.handleClearServerKvasirEvents)
		r.Get("/api/fleet/summary", s.handleFleetSummary)
		r.Get("/api/fleet/activity", s.requireAdmin(s.handleFleetActivity))
		r.Get("/api/fleet/metrics", s.handleServersMetricsMini)
		r.Get("/api/fleet/players", s.handleFleetPlayers)
		r.Get("/api/servers/{id}/quiet-hours", s.handleQuietHours)
		r.Get("/api/servers/{id}/query", s.handleServerQuery)
		r.Get("/api/servers/{id}/battlemetrics", s.handleServerBattleMetrics)
		r.Get("/api/servers/{id}/reachability", s.handleServerReachability)
		r.Get("/api/servers/{id}/jar-update", s.handleJarUpdate)
		r.Get("/api/servers/{id}/mods", s.handleModList)
		r.Get("/api/servers/{id}/mods/search", s.handleModSearch)
		r.Post("/api/servers/{id}/mods/install", s.handleModInstall)
		r.Post("/api/servers/{id}/mods/update", s.handleModUpdate) // ?file=<name>.jar
		r.Delete("/api/servers/{id}/mods", s.handleModRemove)      // ?file=<name>.jar
		r.Get("/api/servers/{id}/dayz/economy", s.handleDayzEconomy)
		r.Get("/api/servers/{id}/dayz/mods", s.handleDayzMods)
		r.Post("/api/servers/{id}/dayz/mods", s.handleDayzAddMod)
		r.Delete("/api/servers/{id}/dayz/mods", s.handleDayzRemoveMod) // ?id=<wsid>
		r.Put("/api/servers/{id}/dayz/mods/order", s.handleDayzReorderMods)
		r.Get("/api/servers/{id}/dayz/mods/search", s.handleDayzSearchMods) // ?q=
		r.Post("/api/servers/{id}/dayz/mods/suggest", s.handleDayzSuggestMods)
		r.Post("/api/servers/{id}/dayz/min-lifetime", s.handleDayzMinLifetime)
		r.Post("/api/servers/{id}/dayz/globals", s.handleDayzGlobals)
		r.Post("/api/servers/{id}/dayz/register-types", s.handleDayzRegisterTypes)
		r.Get("/api/servers/{id}/dayz/mod-loot", s.handleDayzModLoot)
		r.Post("/api/servers/{id}/dayz/import-mod-types", s.handleDayzImportModTypes)
		r.Post("/api/servers/{id}/dayz/reset", s.handleDayzResetNorn)
		r.Post("/api/servers/{id}/rcon", s.handleServerRcon)
		r.Get("/api/servers/{id}/admin-log", s.handleAdminLog)
		r.Post("/api/servers/{id}/admin-log/digest", s.handleAdminLogDigest)
		r.Post("/api/servers/{id}/explain", s.handleExplainError)
		r.Post("/api/servers/{id}/config-advice", s.handleConfigAdvice)
		r.Get("/api/servers/{id}/players", s.handleListPlayers)
		r.Post("/api/servers/{id}/players/kick", s.handleKickPlayer)
		r.Post("/api/servers/{id}/players/ban", s.handleDayzBan)
		r.Post("/api/servers/{id}/players/broadcast", s.handleBroadcast)
		r.Post("/api/servers/{id}/players/lock", s.handleLockServer)
		r.Get("/api/servers/{id}/logs", s.handleServerLogs) // WebSocket
		r.Get("/api/servers/{id}/logs/export", s.handleExportServerLogs)
		r.Get("/api/servers/{id}/console", s.handleConsole) // WebSocket

		// Domains overview (NPM / Cloudflare subdomains; RBAC-filtered like the server list)
		r.Get("/api/domains", s.handleListDomains)
		r.Get("/api/domains/cloudflare", s.requireAdmin(s.handleCloudflareIngress))
		r.Get("/api/domains/{id}/check", s.handleCheckDomain)

		// Files
		r.Get("/api/servers/{id}/files", s.handleListFiles)
		r.Get("/api/servers/{id}/files/content", s.handleReadFile)
		r.Put("/api/servers/{id}/files/content", s.handleWriteFile)
		r.Get("/api/servers/{id}/files/versions", s.handleListFileVersions)
		r.Get("/api/servers/{id}/files/versions/{vid}", s.handleGetFileVersion)
		r.Delete("/api/servers/{id}/files", s.handleDeleteFile)
		r.Post("/api/servers/{id}/files/upload", s.handleUploadFile)
		r.Post("/api/servers/{id}/files/mkdir", s.handleMkdir)
		r.Get("/api/servers/{id}/files/download", s.handleDownloadFile)

		// Backup targets (admin-only global config)
		r.Get("/api/backup-policy", s.requireAdmin(s.handleGetBackupPolicy))
		r.Put("/api/backup-policy", s.requireAdmin(s.handleSetBackupPolicy))
		r.Get("/api/backup/targets", s.requireAdmin(s.handleListBackupTargets))
		r.Post("/api/backup/targets", s.requireAdmin(s.handleCreateBackupTarget))
		r.Put("/api/backup/targets/{id}", s.requireAdmin(s.handleUpdateBackupTarget))
		r.Delete("/api/backup/targets/{id}", s.requireAdmin(s.handleDeleteBackupTarget))
		r.Post("/api/backup/targets/{id}/test", s.requireAdmin(s.handleTestBackupTarget))
		r.Get("/api/backup/browse", s.requireAdmin(s.handleBrowseDirs))

		// Backups (per-server, RBAC: server.backup)
		r.Get("/api/servers/{id}/backups", s.handleListBackups)
		r.Post("/api/servers/{id}/backup", s.handleRunBackup)
		r.Post("/api/backups/{id}/restore", s.handleRestoreBackup)
		r.Get("/api/backups/{id}/download", s.handleDownloadBackup)
		r.Post("/api/backups/{id}/verify", s.handleVerifyBackup)
		r.Get("/api/settings/backup-verify", s.requireAdmin(s.handleGetBackupVerify))
		r.Put("/api/settings/backup-verify", s.requireAdmin(s.handleSetBackupVerify))
		// The value itself also rides on /api/auth/me, so every caller's UI knows
		// whether to ask; only changing it is admin-only.
		// Model Context Protocol — one endpoint Claude (or any MCP client) drives
		// the panel through. GET/DELETE answer 405: no server-initiated stream,
		// no sessions.
		r.Get("/api/mcp/info", s.handleMCPInfo)
		r.Get("/api/mcp/connections", s.handleListConnections)
		r.Delete("/api/mcp/connections/{id}", s.handleRevokeConnection)
		r.Post("/api/mcp", s.handleMCP)
		r.Get("/api/mcp", s.handleMCPUnsupported)
		r.Delete("/api/mcp", s.handleMCPUnsupported)
		// Panel profile (apps / gaming / hybrid) + its setup guide. The effective
		// profile also rides on /api/auth/me so every user's UI follows it.
		r.Get("/api/settings/panel-profile", s.requireAdmin(s.handleGetPanelProfile))
		r.Put("/api/settings/panel-profile", s.requireAdmin(s.handleSetPanelProfile))
		r.Get("/api/settings/confirm-actions", s.requireAdmin(s.handleGetConfirmActions))
		r.Put("/api/settings/confirm-actions", s.requireAdmin(s.handleSetConfirmActions))
		r.Delete("/api/backups/{id}", s.handleDeleteBackup)

		// Schedules
		r.Get("/api/schedules", s.handleListSchedules)
		r.Post("/api/schedules", s.handleCreateSchedule)
		r.Put("/api/schedules/{id}", s.handleUpdateSchedule)
		r.Delete("/api/schedules/{id}", s.handleDeleteSchedule)
		r.Post("/api/schedules/{id}/run", s.handleRunSchedule)
		r.Get("/api/schedules/{id}/runs", s.handleScheduleRuns)

		// Public status page config (admin-only)
		r.Get("/api/settings/status-page", s.requireAdmin(s.handleGetStatusSettings))
		r.Put("/api/settings/status-page", s.requireAdmin(s.handleSetStatusSettings))

		// Steam authorization (admin-only)
		r.Get("/api/steam/account", s.requireAdmin(s.handleGetSteamAccount))
		r.Post("/api/steam/send-code", s.requireAdmin(s.handleSteamSendCode))
		r.Post("/api/steam/authorize", s.requireAdmin(s.handleAuthorizeSteam))
		r.Delete("/api/steam/account", s.requireAdmin(s.handleDeleteSteamAccount))

		// AI assistant config (admin-only; advisory features are opt-in)
		r.Get("/api/ai/config", s.requireAdmin(s.handleGetAIConfig))
		r.Put("/api/ai/config", s.requireAdmin(s.handleSetAIConfig))
		r.Post("/api/ai/config/test", s.requireAdmin(s.handleTestAIConfig))
		r.Post("/api/ai/health-digest", s.requireAdmin(s.handleHealthDigest))
		r.Post("/api/ai/plan", s.handleAIPlan)                // propose actions from natural language (never executes)
		r.Post("/api/ai/plan/execute", s.handleAIPlanExecute) // run confirmed actions (re-checks RBAC)
		r.Get("/api/ai/chat/ws", s.handleAIChatWS)            // Dashboard Kvasir chat (streams; proposals confirmed via plan/execute)

		// Beacon (voluntary install ping) — config + collected stats (admin-only)
		r.Get("/api/settings/steam-web-api-key", s.requireAdmin(s.handleGetSteamKey))
		r.Put("/api/settings/steam-web-api-key", s.requireAdmin(s.handleSetSteamKey))
		r.Get("/api/watchers", s.requireAdmin(s.handleListWatchers)) // ?server_id=
		r.Post("/api/watchers", s.requireAdmin(s.handleCreateWatcher))
		r.Put("/api/watchers/{id}", s.requireAdmin(s.handleUpdateWatcher))
		r.Delete("/api/watchers/{id}", s.requireAdmin(s.handleDeleteWatcher))
		r.Post("/api/servers/{id}/watchers/suggest", s.requireAdmin(s.handleSuggestWatchers))
		r.Get("/api/blocks", s.requireAdmin(s.handleListBlocks))
		r.Post("/api/blocks", s.requireAdmin(s.handleCreateBlock))
		r.Delete("/api/blocks/{id}", s.requireAdmin(s.handleDeleteBlock))
		r.Get("/api/settings/blocking", s.requireAdmin(s.handleGetBlockSettings))
		r.Put("/api/settings/blocking", s.requireAdmin(s.handleSetBlockSettings))
		r.Get("/api/settings/github", s.requireAdmin(s.handleGetGithubSettings))
		r.Put("/api/settings/github", s.requireAdmin(s.handleSetGithubSettings))
		r.Post("/api/settings/github/test", s.requireAdmin(s.handleTestGithubToken))
		r.Get("/api/settings/beacon", s.requireAdmin(s.handleGetBeaconSettings))
		r.Put("/api/settings/beacon", s.requireAdmin(s.handleSetBeaconSettings))
		r.Post("/api/settings/beacon/test", s.requireAdmin(s.handleTestBeacon))
		r.Post("/api/settings/beacon/notice", s.requireAdmin(s.handleAckBeaconNotice))
		r.Get("/api/beacon/stats", s.requireAdmin(s.handleBeaconStats))

		// Security advisories: pulled from the project's repo, shown as a banner.
		// Logins for private container registries (admin; secrets write-only).
		r.Get("/api/registry-logins", s.requireAdmin(s.handleListRegistryLogins))
		r.Post("/api/registry-logins", s.requireAdmin(s.handleSaveRegistryLogin))
		r.Delete("/api/registry-logins/{id}", s.requireAdmin(s.handleDeleteRegistryLogin))
		r.Post("/api/registry-logins/{id}/test", s.requireAdmin(s.handleTestRegistryLogin))
		r.Get("/api/advisories", s.requireAdmin(s.handleAdvisories))
		r.Post("/api/advisories/{id}/ack", s.requireAdmin(s.handleAckAdvisory))

		// Diagnostics for a bug report: an allowlisted summary of this install,
		// rendered for the admin to read before it goes anywhere. See diagnostics.go.
		r.Get("/api/diagnostics", s.requireAdmin(s.handleDiagnostics))

		// Discord status board (admin-only)
		r.Get("/api/settings/discord-status", s.requireAdmin(s.handleGetDiscordStatus))
		r.Put("/api/settings/discord-status", s.requireAdmin(s.handleSetDiscordStatus))
		r.Get("/api/settings/discord-bot", s.requireAdmin(s.handleGetDiscordBot))
		r.Put("/api/settings/discord-bot", s.requireAdmin(s.handleSetDiscordBot))
		r.Post("/api/settings/discord-status/post", s.requireAdmin(s.handlePostDiscordStatus))

		// Notification channels (admin-only)
		r.Get("/api/notifications", s.requireAdmin(s.handleListNotifications))
		r.Post("/api/notifications", s.requireAdmin(s.handleCreateNotification))
		r.Delete("/api/notifications/{id}", s.requireAdmin(s.handleDeleteNotification))
		r.Post("/api/notifications/{id}/test", s.requireAdmin(s.handleTestNotification))

		// Centralized ban management (admin-only)
		r.Get("/api/bans", s.requireAdmin(s.handleListBans))
		r.Post("/api/bans", s.requireAdmin(s.handleCreateBan))
		r.Delete("/api/bans/{id}", s.requireAdmin(s.handleDeleteBan))

		// Violation auto-action rules (admin-only)
		r.Get("/api/violations", s.requireAdmin(s.handleListViolations))
		r.Post("/api/violations", s.requireAdmin(s.handleCreateViolation))
		r.Put("/api/violations/{id}", s.requireAdmin(s.handleUpdateViolation))
		r.Delete("/api/violations/{id}", s.requireAdmin(s.handleDeleteViolation))

		// Message templates (admin)
		r.Get("/api/templates", s.handleListTemplates)
		r.Post("/api/templates", s.requireAdmin(s.handleSaveTemplate))
		r.Delete("/api/templates/{id}", s.requireAdmin(s.handleDeleteTemplate))

		// Realms — list is read-only (the create-server form needs it); mutations
		// are admin-only (a realm is a permission scope; letting a delegate
		// rename/delete one would let them detach servers + strip realm grants).
		r.Get("/api/realms", s.handleListRealms)
		r.Post("/api/realms", s.requireAdmin(s.handleCreateRealm))
		r.Post("/api/realms/reorder", s.requireAdmin(s.handleReorderRealms))
		r.Put("/api/realms/{id}", s.requireAdmin(s.handleUpdateRealm))
		r.Put("/api/realms/{id}/collapsed", s.handleSetRealmCollapsed)
		r.Delete("/api/realms/{id}", s.requireAdmin(s.handleDeleteRealm))

		// Users (admin only)
		r.Get("/api/users", s.requireAdmin(s.handleListUsers))
		r.Post("/api/users", s.requireAdmin(s.handleCreateUser))
		r.Put("/api/users/{id}", s.requireAdmin(s.handleUpdateUser))
		r.Delete("/api/users/{id}", s.requireAdmin(s.handleDeleteUser))
		r.Post("/api/users/{id}/unlock", s.requireAdmin(s.handleUnlockUser))
		r.Get("/api/users/{id}/permissions", s.requireAdmin(s.handleGetUserPermissions))
		r.Put("/api/users/{id}/permissions", s.requireAdmin(s.handleSetUserPermissions))
		r.Get("/api/permissions/catalog", s.requireAdmin(s.handlePermissionsCatalog))

		// Network settings (public hostname / connect address) + UPnP
		r.Get("/api/settings/network", s.handleGetNetworkSettings)
		r.Put("/api/settings/network", s.requireAdmin(s.handleSetNetworkSettings))
		r.Put("/api/settings/panel-name", s.requireAdmin(s.handleSetPanelName))
		r.Get("/api/settings/email", s.requireAdmin(s.handleGetEmailSettings))
		r.Put("/api/settings/email", s.requireAdmin(s.handleSetEmailSettings))
		r.Post("/api/settings/email/test", s.requireAdmin(s.handleTestEmail))
		r.Get("/api/upnp/status", s.requireAdmin(s.handleUPnPStatus))
		r.Get("/api/settings/unifi", s.requireAdmin(s.handleGetUnifiSettings))
		r.Put("/api/settings/unifi", s.requireAdmin(s.handleSetUnifiSettings))
		r.Post("/api/settings/unifi/test", s.requireAdmin(s.handleTestUnifi))
		r.Get("/api/settings/unifi/orphans", s.requireAdmin(s.handleUnifiOrphans))
		r.Post("/api/settings/unifi/cleanup", s.requireAdmin(s.handleUnifiCleanup))
		r.Get("/api/settings/npm", s.requireAdmin(s.handleGetNpmSettings))
		r.Put("/api/settings/npm", s.requireAdmin(s.handleSetNpmSettings))
		r.Post("/api/settings/npm/test", s.requireAdmin(s.handleTestNpm))
		r.Get("/api/settings/cloudflare", s.requireAdmin(s.handleGetCloudflareSettings))
		r.Put("/api/settings/cloudflare", s.requireAdmin(s.handleSetCloudflareSettings))
		r.Post("/api/settings/cloudflare/test", s.requireAdmin(s.handleTestCloudflare))

		// Per-server user delegation (server-centric view of server-scoped grants)
		r.Get("/api/servers/{id}/delegates", s.requireAdmin(s.handleListDelegates))
		r.Put("/api/servers/{id}/delegates", s.requireAdmin(s.handleSetDelegates))

		// Audit log
		r.Get("/api/audit", s.requireAdmin(s.handleAuditLog))
		r.Get("/api/audit/export", s.requireAdmin(s.handleAuditExport))

		// System info
		r.Get("/api/system/info", s.requireAdmin(s.handleSystemInfo))
		r.Get("/api/system/metrics", s.requireAdmin(s.handleSystemMetrics))
		r.Get("/api/system/stats", s.requireAdmin(s.handleSystemStats))
		r.Get("/api/settings/analytics", s.requireAdmin(s.handleGetAnalytics))
		r.Put("/api/settings/analytics", s.requireAdmin(s.handleSetAnalytics))
		r.Post("/api/system/prune-images", s.requireAdmin(s.handlePruneImages))
		r.Get("/api/host/mounts", s.requireAdmin(s.handleHostMountsList))
		r.Get("/api/host/browse", s.requireAdmin(s.handleHostBrowse)) // ?path=
		r.Get("/api/system/os-updates", s.requireAdmin(s.handleOSUpdates))
		r.Get("/api/system/php", s.requireAdmin(s.handlePHPStatus))
		r.Post("/api/system/php/{key}/ack", s.requireAdmin(s.handleAckPHP))
		r.Get("/api/system/backup-coverage", s.requireAdmin(s.handleBackupCoverage))
		r.Post("/api/system/update", s.requireAdmin(s.handleSystemUpdate))
		r.Post("/api/system/check-update", s.requireAdmin(s.handleCheckUpdate))
		r.Get("/api/system/update-status", s.requireAdmin(s.handleUpdateStatus))
		r.Get("/api/system/auto-update", s.requireAdmin(s.handleGetAutoUpdate))
		r.Post("/api/system/auto-update", s.requireAdmin(s.handleSetAutoUpdate))
	})

	// Ahead of the SPA fallback, or the catch-all answers with index.html and a
	// crawler reads HTML where it asked for rules — which is the same as no
	// robots.txt at all, i.e. "index everything".
	r.Get("/robots.txt", handleRobotsTxt)

	// Static assets + SPA fallback (serve index.html for client-side routes).
	r.Handle("/*", s.spaHandler())

	return r
}

// spaHandler serves embedded static files, falling back to index.html for any
// path that isn't an existing asset or an /api route — so deep links like
// /servers/abc work with client-side routing.
func (s *Server) spaHandler() http.HandlerFunc {
	fileServer := http.FileServer(http.FS(s.webFS))
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			http.NotFound(w, r)
			return
		}
		// Does the requested file exist in the embedded FS?
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if p == "" {
			p = "index.html"
		}
		if f, err := s.webFS.Open(p); err == nil {
			f.Close()
			// index.html is composed rather than served straight from the embedded
			// FS: the operator's analytics snippet, if any, goes into its <head>.
			if p == "index.html" {
				s.serveIndex(w, r)
				return
			}
			// Go's FileServer doesn't know .webmanifest; set it for PWA install.
			if strings.HasSuffix(p, ".webmanifest") {
				w.Header().Set("Content-Type", "application/manifest+json")
			}
			fileServer.ServeHTTP(w, r)
			return
		}
		// Fallback: serve index.html for SPA routes.
		s.serveIndex(w, r)
	}
}

// serveIndex writes the app shell with the operator's <head> snippet folded in.
//
// Deliberately no-cache. The document is a few kilobytes and is now a function of
// a setting an admin can change: cached, a snippet change would take effect
// whenever the browser next felt like asking, which reads as "the field did not
// work". The hashed asset bundles it references are still cached normally, so
// this costs one small request per navigation, not a reload of the app.
func (s *Server) serveIndex(w http.ResponseWriter, r *http.Request) {
	b, err := fs.ReadFile(s.webFS, "index.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	snippet, _ := s.analyticsCached(r.Context())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write([]byte(injectAnalytics(string(b), snippet)))
}

// secureHeaders is a method rather than a bare function so the policy can include
// the origins the operator's own analytics snippet needs. Without that the
// snippet loads nowhere and the setting is a decoration.
func (s *Server) secureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		// The SPA loads only its own bundled assets (no inline scripts, no eval), so a
		// strict CSP fits. 'unsafe-inline' is kept for styles only (runtime style
		// injection); frame-ancestors 'none' is the modern clickjacking control.
		h.Set("Content-Security-Policy", s.contentSecurityPolicy(r.Context()))
		// Only assert HSTS when actually served over HTTPS (via the TLS-terminating
		// proxy). Sending it on plain-HTTP LAN access (http://<lan-ip>:8080) would make
		// the browser force HTTPS there and lock the user out.
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

// sameOriginHost reports whether an Origin header names the address this request
// was sent to. Used to block cross-site WebSocket hijacking and cross-origin
// state-changing requests. Behind the TLS proxy/tunnel both reflect the public
// hostname, so legitimate same-origin traffic passes.
//
// The port counts. It did not, and that was the hole: cookies ignore ports and
// SameSite treats two ports on one host as the same site, so the panel's session
// cookie is sent with a request made by a page on http://host:8081 to the panel
// on http://host:8080 — and :8081 is very often one of the panel's own servers,
// whose content a delegate or a compromised WordPress controls. With the port
// ignored, that page could create an admin or open a console.
//
// One case cannot be decided from here and is let through as before: a Host with
// no port, an Origin with an unusual one, and a proxy in between. nginx's $host
// drops the port, so a panel published on https://x:8443 looks exactly like that.
func sameOriginHost(origin, host string, proxied bool) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" {
		return false
	}
	reqHost, reqPort := host, ""
	if h, p, err := net.SplitHostPort(host); err == nil {
		reqHost, reqPort = h, p
	}
	if !strings.EqualFold(u.Hostname(), strings.Trim(reqHost, "[]")) {
		return false
	}
	defaultPort := map[string]string{"http": "80", "https": "443", "ws": "80", "wss": "443"}[strings.ToLower(u.Scheme)]
	originPort := u.Port()
	if originPort == "" {
		originPort = defaultPort
	}
	if reqPort == "" {
		return originPort == defaultPort || proxied
	}
	if reqPort == originPort {
		return true
	}
	// "x:443" behind a proxy that terminates TLS and forwards the Host as it came.
	return proxied && (reqPort == "80" || reqPort == "443") && originPort == defaultPort
}

// viaProxy reports whether a reverse proxy handled this request. A page cannot
// add these headers to a cross-origin request without a preflight, which the
// CORS policy refuses — so their presence says something about the path, not
// about what the page wanted.
func viaProxy(r *http.Request) bool {
	return r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("X-Forwarded-Proto") != "" || r.Header.Get("X-Forwarded-Host") != ""
}

func checkBrowserOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// CSRF defense-in-depth: reject state-changing requests whose Origin doesn't
		// match this host. Bearer/API-token automation sends no Origin (passes); a
		// same-origin browser matches. This backs up the SameSite=Strict cookie so it
		// isn't the only CSRF layer.
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			if o := r.Header.Get("Origin"); o != "" && !sameOriginHost(o, r.Host, viaProxy(r)) {
				jsonError(w, "cross-origin request blocked", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return checkBrowserOrigin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenStr := extractToken(r)
		if tokenStr == "" {
			s.unauthorized(w, r)
			return
		}
		// MCP connector tokens are checked FIRST: they are issued with the prefix
		// "ygg_mcp_", which also matches the plain API-token prefix "ygg_", so the
		// order of these two branches is what makes them distinguishable at all.
		if strings.HasPrefix(tokenStr, oauthTokenPrefix) {
			// A connector token is good for the MCP endpoint and nothing else.
			//
			// It used to be good for every route, because the only check was on
			// the token's AUDIENCE string rather than on the path being asked
			// for, and the claims it produced carry no scope for scopeAllows to
			// enforce. So the token the consent screen describes as "read your
			// servers and their logs, and start, stop or restart them" also
			// reached /api/panel/export, which decrypts every integration
			// secret, TOTP secret and password hash in the panel.
			//
			// Exactly the JSON-RPC endpoint, not a prefix: /api/mcp/connections
			// revokes connections and /api/mcp/info is for the signed-in web UI.
			// A connector has no business in either, and HasPrefix would hand it
			// both.
			if r.URL.Path != mcpResourcePath {
				s.unauthorized(w, r)
				return
			}
			claims := s.claimsForOAuthToken(r, tokenStr)
			if claims == nil {
				s.unauthorized(w, r)
				return
			}
			r = r.WithContext(withClaims(r.Context(), claims))
			next.ServeHTTP(w, r)
			return
		}
		// API tokens (prefix) authenticate automation as their owning user.
		if strings.HasPrefix(tokenStr, auth.APITokenPrefix) {
			claims := s.claimsForAPIToken(r, tokenStr)
			if claims == nil {
				jsonError(w, "invalid api token", http.StatusUnauthorized)
				return
			}
			// Enforced HERE, in the one place every API-token request passes
			// through, rather than in each handler. A scope checked per endpoint
			// is a scope that stops covering the endpoint somebody adds next
			// month, and nothing would fail to remind them.
			if !scopeAllows(claims, r.Method, r.URL.Path) {
				jsonError(w, "this token's scope does not allow that", http.StatusForbidden)
				return
			}
			r = r.WithContext(withClaims(r.Context(), claims))
			next.ServeHTTP(w, r)
			return
		}
		claims, err := auth.ParseToken(tokenStr, s.cfg.Auth.SecretKey)
		if err != nil {
			jsonError(w, "invalid token", http.StatusUnauthorized)
			return
		}
		// Re-validate against the live DB: disabling a user, changing their role, or
		// logging out (token_version bump) takes effect immediately rather than waiting
		// for the JWT to expire. The current role is used, not the one baked in the token.
		var role string
		var disabled, ver int
		if s.db.QueryRowContext(r.Context(), "SELECT role, disabled, COALESCE(token_version,0) FROM users WHERE id=?", claims.UserID).
			Scan(&role, &disabled, &ver) != nil || disabled == 1 || ver != claims.Ver {
			jsonError(w, "session expired", http.StatusUnauthorized)
			return
		}
		claims.Role = role
		r = r.WithContext(withClaims(r.Context(), claims))
		next.ServeHTTP(w, r)
	}))
}

// unauthorized answers a failed authentication. On the MCP endpoint it also says
// WHERE to get a token, which is how an MCP client discovers the OAuth flow: the
// spec has it read the resource-metadata URL out of this header after a 401.
func (s *Server) unauthorized(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, mcpResourcePath) {
		w.Header().Set("WWW-Authenticate",
			fmt.Sprintf(`Bearer resource_metadata="%s%s"`, panelBaseURL(r), oauthMetadataPath))
	}
	jsonError(w, "unauthorized", http.StatusUnauthorized)
}

// claimsForAPIToken resolves an API token to its owner's claims, or nil.
func (s *Server) claimsForAPIToken(r *http.Request, token string) *auth.Claims {
	hash := auth.HashToken(token)
	var userID, username, role, scope string
	err := s.db.QueryRowContext(r.Context(), `
		SELECT u.id, u.username, u.role, COALESCE(t.scope,'') FROM api_tokens t
		JOIN users u ON u.id = t.user_id
		WHERE t.token_hash=? AND u.disabled=0`, hash).Scan(&userID, &username, &role, &scope)
	if err != nil {
		return nil
	}
	s.db.Exec("UPDATE api_tokens SET last_used_at=datetime('now') WHERE token_hash=?", hash)
	return &auth.Claims{UserID: userID, Username: username, Role: role, Scope: scope}
}

// serverSubpath splits "/api/servers/<id>/<rest>" into its id and remainder.
// rest is "" for the server itself. Returns ok=false for anything that is not
// under /api/servers/.
//
// Parsing rather than prefix-matching, because a scope that allowed
// "/api/servers/" + anything ending in the right word would also allow paths
// nobody intended — the allowlist has to mean the segment, not the suffix.
func serverSubpath(path string) (id, rest string, ok bool) {
	const prefix = "/api/servers/"
	if !strings.HasPrefix(path, prefix) {
		return "", "", false
	}
	tail := strings.TrimPrefix(path, prefix)
	if tail == "" {
		return "", "", false
	}
	if i := strings.IndexByte(tail, '/'); i >= 0 {
		return tail[:i], tail[i+1:], true
	}
	return tail, "", true
}

// scopeAllows reports whether a request's claims permit this method+path.
//
// A scope is a ceiling, never a grant: it can only take authority away from what
// the role already allows. An unscoped token (every token that existed before
// scopes, and the default for new ones) is unaffected.
//
// The allowlist is on the METHOD as well as the path. A transfer token that
// could POST to the export path would be a transfer token that could trigger
// work on the source, and the whole point is that it can only read.
func scopeAllows(claims *auth.Claims, method, path string) bool {
	if claims == nil || claims.Scope == "" {
		return true
	}
	switch claims.Scope {
	case auth.ScopeTransfer:
		if method != http.MethodGet {
			return false
		}
		// Listing servers, so the other panel can show you what it can pull, and
		// exporting one. Nothing else — not settings, not logs, not the console.
		if path == "/api/servers" {
			return true
		}
		// Exactly /api/servers/{id}/export. A suffix match also let through
		// …/logs/export and …/install/log/export, which the line above says it does not.
		rest, ok := strings.CutPrefix(path, "/api/servers/")
		if !ok {
			return false
		}
		id, tail, ok := strings.Cut(rest, "/")
		return ok && id != "" && tail == "export"

	case auth.ScopeLink:
		// Enough for another panel to show this one's servers and operate them.
		// NOT export: a bundle carries decrypted secrets, and a controller that
		// only needs to press Start has no business reading them. That is what
		// ScopeTransfer is for, and the two are deliberately separate so linking
		// a host and being able to copy it off are different grants.
		if method == http.MethodGet {
			switch path {
			case "/api/servers", "/api/fleet/summary", "/api/fleet/metrics":
				return true
			}
			// One server's own page: status, stats, history. Not its files, not
			// its console, not its backups.
			if id, rest, ok := serverSubpath(path); ok && id != "" {
				switch rest {
				case "", "stats", "history":
					return true
				}
			}
			return false
		}
		if method == http.MethodPost {
			if id, rest, ok := serverSubpath(path); ok && id != "" {
				switch rest {
				case "start", "stop", "restart", "safe-restart":
					return true
				}
			}
		}
		return false
	default:
		// An unknown scope is a token this build does not understand. Refuse it
		// rather than fall through to full access — a scope added by a newer
		// version must not silently become "allowed everything" on an older one.
		return false
	}
}

func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		claims := claimsFromContext(r.Context())
		if claims == nil || claims.Role != "admin" {
			jsonError(w, "forbidden", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}
