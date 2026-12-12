package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"iot-gateway/internal/auth"
	"iot-gateway/internal/protocol"
	"iot-gateway/internal/receipt"
	"iot-gateway/internal/snapshot"
	"iot-gateway/internal/storage"
	"iot-gateway/internal/transport"
)

var validTilePathRe = regexp.MustCompile(`^(fallback\.png|[0-9]{1,2}/[0-9]{1,7}/[0-9]{1,7}\.png)$`)

// Config wires all domain engines into the :8090 HTTP/WebSocket API server.
type Config struct {
	LocalPreview    bool
	Production      bool
	NocoBaseEnabled func() bool
	AllowedOrigins  string
	ListenAddr      string
	IngressAddr     string
	PublicDir       string
	TilesDir        string
	Auth            *auth.Manager
	Registry        *protocol.Registry
	Hub             *snapshot.Hub
	Storage         *storage.Manager
	Receipts        *receipt.Engine
	Guard           *transport.SecurityGuard
}

// Server exposes the V2.0 session-authenticated /api/v1/* REST endpoints, /ws/realtime WebSocket stream,
// safe /tiles/* offline tile server, and optional /app/public static SPA fallback.
type Server struct {
	cfg        Config
	httpServer *http.Server
}

// NewServer builds the Go 1.22+ ServeMux HTTP & WebSocket server.
func NewServer(cfg Config) *Server {
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = ":8090"
	}
	if cfg.Auth == nil {
		cfg.Auth = auth.NewManager(auth.DefaultSessionTTL)
	}
	if cfg.Storage != nil {
		cfg.Storage.AttachAuthManager(cfg.Auth)
	}
	if cfg.Hub != nil {
		cfg.Auth.SetRevocationHooks(
			func(token string) {
				cfg.Hub.DisconnectBySession(token)
			},
			func(account string) {
				cfg.Hub.DisconnectByAccount(account)
			},
		)
	}
	s := &Server{cfg: cfg}
	mux := http.NewServeMux()
	s.registerRoutes(mux)

	s.httpServer = &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           corsMiddleware(mux, cfg),
		ReadHeaderTimeout: 10 * time.Second,
	}
	return s
}

// AuthManager returns the active session & user authentication manager.
func (s *Server) AuthManager() *auth.Manager {
	return s.cfg.Auth
}

// Handler returns the root HTTP handler (convenient for httptest verification).
func (s *Server) Handler() http.Handler {
	return s.httpServer.Handler
}

// Start runs the HTTP/WS server until Shutdown or error.
func (s *Server) Start(ctx context.Context) error {
	errCh := make(chan error, 1)
	go func() {
		if err := s.httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-time.After(25 * time.Millisecond):
		go func() {
			<-ctx.Done()
			shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = s.httpServer.Shutdown(shutCtx)
		}()
		return nil
	}
}

func (s *Server) registerRoutes(mux *http.ServeMux) {
	// 1. Public Health & Session Authentication Endpoints
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	mux.HandleFunc("POST /api/v1/auth/login", s.handleAuthLogin)
	mux.HandleFunc("POST /api/v1/auth/logout", s.handleAuthLogout)

	// 2. Authenticated Session Identity, Admin Auth Subrequest, User Management & Partition Maintenance
	mux.HandleFunc("GET /api/v1/auth/me", s.handleAuthMe)
	mux.HandleFunc("GET /api/v1/auth/verify-admin", s.handleVerifyAdmin)
	mux.HandleFunc("GET /api/v1/auth/users", s.handleListAuthUsers)
	mux.HandleFunc("POST /api/v1/auth/users", s.handleCreateAuthUser)
	mux.HandleFunc("PATCH /api/v1/auth/users/{account}", s.handlePatchAuthUser)
	mux.HandleFunc("PUT /api/v1/auth/users/{account}", s.handlePatchAuthUser)
	mux.HandleFunc("POST /api/v1/admin/maintenance/partitions", s.handleAdminPartitionMaintenance)

	// 3. Protocol Templates & Hex Previewer (mutations require canEditNocode)
	mux.HandleFunc("GET /api/v1/protocols", s.handleListProtocols)
	mux.HandleFunc("POST /api/v1/protocols", s.handleCreateProtocol)
	mux.HandleFunc("PUT /api/v1/protocols/{id}", s.handleUpdateProtocol)
	mux.HandleFunc("POST /api/v1/protocols/preview", s.handlePreviewProtocol)

	// 4. Controlled No-Code Tables, Dynamic Columns & Combined Storage Policies (mutations require canEditNocode)
	mux.HandleFunc("GET /api/v1/nocode/tables", s.handleListNoCodeTables)
	mux.HandleFunc("POST /api/v1/nocode/tables", s.handleCreateNoCodeTable)
	mux.HandleFunc("POST /api/v1/nocode/tables/{tableName}/columns", s.handleAddNoCodeColumn)
	mux.HandleFunc("PATCH /api/v1/nocode/tables/{tableName}/columns/{colKey}", s.handlePatchNoCodeColumn)
	mux.HandleFunc("PUT /api/v1/nocode/tables/{tableName}/columns/{colKey}", s.handlePatchNoCodeColumn)
	mux.HandleFunc("PUT /api/v1/nocode/tables/{tableName}/policy", s.handleUpdateTablePolicy)
	mux.HandleFunc("POST /api/v1/nocode/tables/{tableName}/policy", s.handleUpdateTablePolicy)

	// 5. Field Mappings (mutations require canEditNocode)
	mux.HandleFunc("GET /api/v1/mappings", s.handleListMappings)
	mux.HandleFunc("POST /api/v1/mappings", s.handleUpsertMappings)
	mux.HandleFunc("DELETE /api/v1/mappings/{id}", s.handleDeleteMapping)

	// 6. Multi-Table Relational Ledgers (projects, sites, terminals, maintenance_records — RLS-scoped)
	mux.HandleFunc("GET /api/v1/ledgers/{entity}", s.handleListLedger)
	mux.HandleFunc("POST /api/v1/ledgers/{entity}", s.handleCreateLedger)
	mux.HandleFunc("POST /api/v1/ledgers/terminals/{id}/claim", s.handleUpdateLedger)
	mux.HandleFunc("PUT /api/v1/ledgers/{entity}/{id}", s.handleUpdateLedger)
	mux.HandleFunc("PATCH /api/v1/ledgers/{entity}/{id}", s.handleUpdateLedger)
	mux.HandleFunc("DELETE /api/v1/ledgers/{entity}/{id}", s.handleDeleteLedger)

	// 7. Uncapped Paginated No-Code Query & Streaming UTF-8 BOM CSV Export
	mux.HandleFunc("POST /api/v1/query/execute", s.handleQueryExecute)
	mux.HandleFunc("POST /api/v1/query/export", s.handleQueryExport)
	mux.HandleFunc("GET /api/v1/query/export", s.handleQueryExportGET)

	// 8. Realtime Snapshots, Rigorous Command Receipts, Anomalies & UI Layouts
	mux.HandleFunc("GET /api/v1/realtime/snapshots", s.handleRealtimeSnapshots)
	mux.HandleFunc("POST /api/v1/commands/send", s.handleSendCommand)
	mux.HandleFunc("GET /api/v1/commands/logs", s.handleListCommandLogs)
	mux.HandleFunc("GET /api/v1/anomalies", s.handleListAnomalies)
	mux.HandleFunc("GET /api/v1/layouts", s.handleListLayouts)
	mux.HandleFunc("POST /api/v1/layouts", s.handleSaveLayout)
	mux.HandleFunc("PUT /api/v1/layouts", s.handleSaveLayout)
	mux.HandleFunc("POST /api/v1/layouts/{layoutKey}", s.handleSaveLayout)
	mux.HandleFunc("PUT /api/v1/layouts/{layoutKey}", s.handleSaveLayout)

	// 9. 1-Second Session-Authenticated Realtime WebSocket
	mux.HandleFunc("GET /ws/realtime", s.handleRealtimeWS)

	// 10. Safe Offline Map Tiles & Static SPA Fallback
	mux.HandleFunc("/", s.handleStaticFallback)
}

// requireAuth strictly verifies the server-side session token (Cookie `iot_session` or `Authorization: Bearer <token>`,
// plus `?token=` ONLY when allowQueryToken=true for WebSocket handshakes).
// NEVER trusts `X-User-Account` header or `?account=` query parameter (#2)!
func (s *Server) requireAuth(w http.ResponseWriter, r *http.Request, allowQueryToken bool) (auth.User, bool) {
	user, _, err := s.cfg.Auth.AuthenticateRequest(r, allowQueryToken)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "未登录或登录会话已失效，请重新登录")
		return auth.User{}, false
	}
	return user, true
}

func toUserResponse(u auth.User) map[string]any {
	groups := strings.Split(u.AllowedSiteGroup, ",")
	return map[string]any{
		"id":                u.ID,
		"account":           u.Account,
		"displayName":       u.DisplayName,
		"role":              u.Role,
		"allowedSiteGroup":  u.AllowedSiteGroup,
		"allowedSiteGroups": groups,
		"scopes":            u.Scopes, "canManageAssets": u.CanManageAssets, "canAckAlarm": u.CanAckAlarm,
		"canControl":    u.CanControl,
		"canEditNocode": u.CanEditNocode,
		"isActive":      u.IsActive,
		"updatedAt":     u.UpdatedAt,
	}
}

// --- Public Health & Session Authentication Handlers ---

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	_, sum := s.cfg.Hub.BuildScopedSnapshot("admin", snapshot.SiteGroupAll)
	var cidrs []string
	if s.cfg.Guard != nil {
		cidrs = s.cfg.Guard.AllowedCIDRs()
	}
	minBytes := 8
	if s.cfg.Production {
		minBytes = 16
	}
	walStats := s.cfg.Storage.WALStats()
	ingestStats := s.cfg.Storage.IngestStats()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                           true,
		"status":                       "ok",
		"service":                      "iot-gateway",
		"version":                      "2.0.2",
		"capabilities":                 map[string]any{"localPreview": s.cfg.LocalPreview, "passwordMinBytes": minBytes, "nocobaseEnabled": s.cfg.NocoBaseEnabled != nil && s.cfg.NocoBaseEnabled(), "templatesReady": s.cfg.Storage.TemplatesReady()},
		"specStatus":                   protocol.SpecStatusPendingBoardLock,
		"specStatusLabel":              protocol.SpecStatusLabelPending,
		"timestamp":                    time.Now().UTC().Format(time.RFC3339),
		"tcpIngress":                   s.cfg.IngressAddr,
		"udpIngress":                   s.cfg.IngressAddr,
		"pgConfigured":                 s.cfg.Storage.PGEnabled(),
		"dbConnected":                  s.cfg.Storage.IsDBConnected(),
		"authStoreReady":               s.cfg.Auth.IsDBSynced(),
		"walBufferedCount":             walStats.PendingCount,
		"walPendingCount":              walStats.PendingCount,
		"walStats":                     walStats,
		"ingestStats":                  ingestStats,
		"framesReceivedTotal":          ingestStats.TotalFramesReceived,
		"framesPersistedTotal":         ingestStats.PersistedRows,
		"framesThrottledByPolicyTotal": ingestStats.ThrottledByPolicy,
		"framesWalQueuedTotal":         ingestStats.WALQueued,
		"framesFailedTotal":            ingestStats.FailedFrames,
		"onlineTerminals":              sum.Online,
		"offlineTerminals":             sum.Offline,
		"alarmTerminals":               sum.Alarm,
		"unknownLocationTerminals":     sum.UnknownLocation,
		"totalTerminals":               sum.Total,
		"framesPerSec":                 sum.FramesPerSec,
		"wsClients":                    s.cfg.Hub.SubscriberCount(),
		"allowedCidrs":                 cidrs,
	})
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Account  string `json:"account"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	acct := firstNonEmpty(req.Account, req.Username)
	sess, err := s.cfg.Auth.Login(acct, req.Password)
	if err != nil {
		if errors.Is(err, auth.ErrAuthBackendUnavailable) {
			writeError(w, http.StatusServiceUnavailable, "AUTH_STORE_UNAVAILABLE", "认证目录尚未与 PostgreSQL 同步完成，拒绝降级使用内置演示口令，请稍后重试")
			return
		}
		if errors.Is(err, auth.ErrDemoPasswordForbiddenInProd) {
			writeError(w, http.StatusForbidden, "DEMO_PASSWORD_ROTATION_REQUIRED", "生产模式禁止使用默认演示密码登录，请先轮换管理员与运维账号密码")
			return
		}
		if errors.Is(err, auth.ErrAccountDisabled) {
			writeError(w, http.StatusForbidden, "ACCOUNT_DISABLED", "该账号已被停用，请联系管理员")
			return
		}
		writeError(w, http.StatusUnauthorized, "INVALID_CREDENTIALS", "账号或密码错误")
		return
	}

	maxAge := int(time.Until(sess.ExpiresAt).Seconds())
	if maxAge <= 0 {
		maxAge = 43200
	}
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    sess.Token,
		Path:     "/",
		HttpOnly: true, Secure: s.cfg.Production || r.TLS != nil,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"authenticated": true,
		"token":         sess.Token,
		"expiresAt":     sess.ExpiresAt,
		"user":          toUserResponse(sess.User),
	})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	tok := auth.ExtractToken(r, false)
	if tok != "" {
		if err := s.cfg.Auth.Logout(tok); err != nil {
			writeError(w, 503, "LOGOUT_UNAVAILABLE", "会话注销失败，请重试")
			return
		}
		if s.cfg.Hub != nil {
			s.cfg.Hub.DisconnectBySession(tok)
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true, Secure: s.cfg.Production || r.TLS != nil,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true,
	})
}

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"authenticated": true,
		"user":          toUserResponse(user),
	})
}

// handleVerifyAdmin supports nginx `auth_request` subrequests (e.g. protecting `/nocobase*`)
// and admin-only route guards: 401 when unauthenticated, 403 for non-admin operators, 200 for global_admin.
func (s *Server) handleVerifyAdmin(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	if !auth.IsAdmin(user) {
		writeError(w, http.StatusForbidden, "FORBIDDEN_ADMIN_ONLY", "仅全局管理员可访问高级后台与 NocoBase 控制台")
		return
	}
	w.Header().Set("X-Auth-Account", user.Account)
	w.Header().Set("X-Auth-Role", user.Role)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"admin":   true,
		"account": user.Account,
		"role":    user.Role,
	})
}

func (s *Server) handleListAuthUsers(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	if !auth.IsAdmin(user) {
		writeError(w, http.StatusForbidden, "FORBIDDEN_ADMIN_ONLY", "仅全局管理员可查看与管理账号权限")
		return
	}
	users := s.cfg.Auth.ListUsers()
	out := make([]map[string]any, 0, len(users))
	for _, u := range users {
		out = append(out, toUserResponse(u))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"users": out,
		"items": out,
		"data":  out,
		"total": len(out),
	})
}

func (s *Server) handleCreateAuthUser(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	if !auth.IsAdmin(user) {
		writeError(w, http.StatusForbidden, "FORBIDDEN_ADMIN_ONLY", "仅全局管理员可创建账号")
		return
	}
	var req struct {
		Account          string       `json:"account"`
		DisplayName      string       `json:"displayName"`
		Role             string       `json:"role"`
		Password         string       `json:"password"`
		Scopes           []auth.Scope `json:"scopes"`
		AllowedSiteGroup string       `json:"allowedSiteGroup"`
		CanControl       *bool        `json:"canControl"`
		CanEditNocode    *bool        `json:"canEditNocode"`
		IsActive         *bool        `json:"isActive"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if s.cfg.Production && !auth.StrongSecret(req.Password, 16) {
		writeError(w, 400, "WEAK_PASSWORD", "正式环境请使用至少 16 字节的非示例口令")
		return
	}
	if len(req.Password) < 8 {
		writeError(w, http.StatusBadRequest, "WEAK_PASSWORD", "密码长度至少需要 8 位")
		return
	}
	pwHash, err := auth.HashPassword(req.Password)
	if err != nil {
		writeError(w, http.StatusBadRequest, "HASH_PASSWORD_FAILED", err.Error())
		return
	}

	grp := strings.ToUpper(strings.TrimSpace(req.AllowedSiteGroup))
	if (req.Scopes != nil && len(req.Scopes) == 0) || (req.Scopes == nil && grp == "") {
		writeError(w, 400, "INVALID_SCOPE", "请选择站点组")
		return
	}
	canControl := false
	if req.CanControl != nil {
		canControl = *req.CanControl
	}
	canEdit := false
	if req.CanEditNocode != nil {
		canEdit = *req.CanEditNocode
	}
	isActive := true
	if req.IsActive != nil {
		isActive = *req.IsActive
	}
	role := strings.TrimSpace(req.Role)
	if role == "" {
		role = "site_operator"
	}
	saved, err := s.cfg.Storage.SaveAuthUser(r.Context(), auth.User{
		Account:          req.Account,
		DisplayName:      req.DisplayName,
		Role:             role,
		AllowedSiteGroup: grp, Scopes: req.Scopes,
		CanControl:    canControl,
		CanEditNocode: canEdit,
		IsActive:      isActive,
		PasswordHash:  pwHash,
	}, true)
	if err != nil {
		switch {
		case errors.Is(err, storage.ErrDuplicateAccount):
			writeError(w, http.StatusConflict, "USER_ALREADY_EXISTS", err.Error())
		case errors.Is(err, storage.ErrInvalidIdentifier):
			writeError(w, http.StatusBadRequest, "INVALID_USER_INPUT", err.Error())
		case errors.Is(err, storage.ErrDatabaseUnavailable):
			writeError(w, http.StatusServiceUnavailable, "DB_UNAVAILABLE", err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "CREATE_USER_FAILED", err.Error())
		}
		return
	}
	pub := toUserResponse(saved)
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":   true,
		"user": pub,
		"item": pub,
	})
}

func (s *Server) handlePatchAuthUser(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	if !auth.IsAdmin(user) {
		writeError(w, http.StatusForbidden, "FORBIDDEN_ADMIN_ONLY", "仅全局管理员可修改账号权限")
		return
	}
	targetAcct := strings.ToLower(strings.TrimSpace(r.PathValue("account")))
	existing, exists := s.cfg.Auth.GetUserWithHash(targetAcct)
	if !exists {
		writeError(w, http.StatusNotFound, "USER_NOT_FOUND", "目标账号不存在")
		return
	}

	var req struct {
		DisplayName      *string      `json:"displayName"`
		Role             *string      `json:"role"`
		Password         *string      `json:"password"`
		Scopes           []auth.Scope `json:"scopes"`
		AllowedSiteGroup *string      `json:"allowedSiteGroup"`
		CanControl       *bool        `json:"canControl"`
		CanEditNocode    *bool        `json:"canEditNocode"`
		IsActive         *bool        `json:"isActive"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if strings.EqualFold(targetAcct, "admin") && req.IsActive != nil && !*req.IsActive {
		writeError(w, http.StatusBadRequest, "CANNOT_DISABLE_ROOT_ADMIN", "禁止停用内置全局管理员账号 admin")
		return
	}
	if req.DisplayName != nil && strings.TrimSpace(*req.DisplayName) != "" {
		existing.DisplayName = strings.TrimSpace(*req.DisplayName)
	}
	if req.Role != nil && strings.TrimSpace(*req.Role) != "" {
		existing.Role = strings.TrimSpace(*req.Role)
	}
	if req.Scopes != nil {
		if len(req.Scopes) == 0 {
			writeError(w, 400, "INVALID_SCOPE", "至少选择一组或停用该账号")
			return
		}
		existing.Scopes = req.Scopes
	} else if req.AllowedSiteGroup != nil || req.CanControl != nil || req.CanEditNocode != nil {
		if len(existing.Scopes) > 1 {
			writeError(w, 400, "INVALID_SCOPE", "请逐组设置多组权限")
			return
		}
		existing.Scopes = nil
	}
	if req.AllowedSiteGroup != nil && strings.TrimSpace(*req.AllowedSiteGroup) != "" {
		existing.AllowedSiteGroup = strings.ToUpper(strings.TrimSpace(*req.AllowedSiteGroup))
	}
	if req.CanControl != nil {
		existing.CanControl = *req.CanControl
	}
	if req.CanEditNocode != nil {
		existing.CanEditNocode = *req.CanEditNocode
	}
	if req.IsActive != nil {
		existing.IsActive = *req.IsActive
	}
	if req.Password != nil && strings.TrimSpace(*req.Password) != "" {
		if s.cfg.Production && !auth.StrongSecret(*req.Password, 16) {
			writeError(w, 400, "WEAK_PASSWORD", "正式环境请使用至少 16 字节的非示例口令")
			return
		}
		if len(*req.Password) < 8 {
			writeError(w, http.StatusBadRequest, "WEAK_PASSWORD", "新密码长度至少需要 8 位")
			return
		}
		pwHash, err := auth.HashPassword(*req.Password)
		if err != nil {
			writeError(w, http.StatusBadRequest, "HASH_PASSWORD_FAILED", err.Error())
			return
		}
		existing.PasswordHash = pwHash
	}

	saved, err := s.cfg.Storage.SaveAuthUser(r.Context(), existing, false)
	if err != nil {
		switch {
		case errors.Is(err, storage.ErrInvalidIdentifier), errors.Is(err, storage.ErrForbiddenSiteGroup):
			writeError(w, 400, "INVALID_SCOPE", err.Error())
		case errors.Is(err, storage.ErrNotFound):
			writeError(w, http.StatusNotFound, "USER_NOT_FOUND", err.Error())
		case errors.Is(err, storage.ErrDatabaseUnavailable):
			writeError(w, http.StatusServiceUnavailable, "DB_UNAVAILABLE", err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "UPDATE_USER_FAILED", err.Error())
		}
		return
	}
	pub := toUserResponse(saved)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"user": pub,
		"item": pub,
	})
}

func (s *Server) handleAdminPartitionMaintenance(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	if !user.CanEditSchema() && !auth.IsAdmin(user) {
		writeError(w, http.StatusForbidden, "FORBIDDEN_ADMIN_ONLY", "当前账号无数据库分区维护权限")
		return
	}
	var req struct {
		MonthsAhead   int `json:"monthsAhead"`
		RetentionDays int `json:"retentionDays"`
	}
	if r.ContentLength != 0 {
		_ = readJSON(r, &req)
	}
	res, err := s.cfg.Storage.RunPartitionMaintenance(r.Context(), req.MonthsAhead, req.RetentionDays)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, storage.ErrDatabaseUnavailable) {
			status = http.StatusServiceUnavailable
		}
		writeError(w, status, "PARTITION_MAINTENANCE_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"result":             res,
		"ensuredMonthsAhead": res.MonthsAhead,
		"retentionDays":      res.RetentionDays,
		"walProtected":       res.MinUnreplayedAt != nil,
	})
}

// --- Protocol Templates & Previewer ---

func (s *Server) handleListProtocols(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAuth(w, r, false); !ok {
		return
	}
	if !s.cfg.Storage.TemplatesReady() {
		writeError(w, 503, "TEMPLATES_UNAVAILABLE", "模板状态未知，已暂停控制")
		return
	}
	items := s.cfg.Registry.List()
	presets := s.cfg.Registry.PresetSamples()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"protocols": items,
		"templates": items,
		"items":     items,
		"data":      items,
		"presets":   presets,
		"total":     len(items),
	})
}

func (s *Server) handleCreateProtocol(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	if !user.CanEditSchema() {
		writeError(w, http.StatusForbidden, "NOCODE_EDIT_FORBIDDEN", "当前账号无协议模板创建/编辑权限")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	_ = r.Body.Close()
	if err != nil {
		writeError(w, http.StatusBadRequest, "READ_BODY_FAILED", err.Error())
		return
	}
	var tpl protocol.ProtocolTemplate
	if err := json.Unmarshal(raw, &tpl); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	var activeFlag struct {
		IsActive      *bool `json:"isActive"`
		IsActiveSnake *bool `json:"is_active"`
	}
	_ = json.Unmarshal(raw, &activeFlag)
	if activeFlag.IsActive != nil {
		tpl.IsActive = *activeFlag.IsActive
	} else if activeFlag.IsActiveSnake != nil {
		tpl.IsActive = *activeFlag.IsActiveSnake
	} else {
		tpl.IsActive = true
	}

	tpl.Revision = 0
	saved, err := s.cfg.Storage.SaveProtocolTemplate(r.Context(), tpl)
	if errors.Is(err, storage.ErrInvalidIdentifier) {
		writeError(w, 400, "INVALID_TEMPLATE", err.Error())
		return
	}
	if errors.Is(err, storage.ErrTemplateStale) {
		writeError(w, 409, "TEMPLATE_STALE", err.Error())
		return
	}
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, storage.ErrDatabaseUnavailable) {
			status = http.StatusServiceUnavailable
		}
		writeError(w, status, "SAVE_PROTOCOL_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":       true,
		"protocol": saved,
		"template": saved,
		"item":     saved,
		"data":     saved,
	})
}

func (s *Server) handleUpdateProtocol(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	if !user.CanEditSchema() {
		writeError(w, http.StatusForbidden, "NOCODE_EDIT_FORBIDDEN", "当前账号无协议模板修改权限")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	_ = r.Body.Close()
	if err != nil {
		writeError(w, http.StatusBadRequest, "READ_BODY_FAILED", err.Error())
		return
	}
	var tpl protocol.ProtocolTemplate
	if existing, exists := s.cfg.Registry.GetStrict(id); exists {
		tpl = existing
		tpl.Revision = 0
	} else {
		writeError(w, 409, "TEMPLATE_STALE", "模板已删除")
		return
	}
	if err := json.Unmarshal(raw, &tpl); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	var activeFlag struct {
		IsActive      *bool `json:"isActive"`
		IsActiveSnake *bool `json:"is_active"`
	}
	_ = json.Unmarshal(raw, &activeFlag)
	if activeFlag.IsActive != nil {
		tpl.IsActive = *activeFlag.IsActive
	} else if activeFlag.IsActiveSnake != nil {
		tpl.IsActive = *activeFlag.IsActiveSnake
	}
	tpl.ID = id
	if tpl.Revision <= 0 {
		writeError(w, 409, "TEMPLATE_STALE", "模板修订号缺失，请刷新")
		return
	}
	saved, err := s.cfg.Storage.SaveProtocolTemplate(r.Context(), tpl)
	if errors.Is(err, storage.ErrInvalidIdentifier) {
		writeError(w, 400, "INVALID_TEMPLATE", err.Error())
		return
	}
	if errors.Is(err, storage.ErrTemplateStale) {
		writeError(w, 409, "TEMPLATE_STALE", err.Error())
		return
	}
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, storage.ErrDatabaseUnavailable) {
			status = http.StatusServiceUnavailable
		}
		writeError(w, status, "UPDATE_PROTOCOL_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"protocol": saved,
		"template": saved,
		"item":     saved,
		"data":     saved,
	})
}

func (s *Server) handlePreviewProtocol(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAuth(w, r, false); !ok {
		return
	}
	var req struct {
		RawHex       string                     `json:"rawHex"`
		Hex          string                     `json:"hex"`
		FrameHex     string                     `json:"frameHex"`
		TemplateID   string                     `json:"templateId"`
		ProtocolID   string                     `json:"protocolId"`
		VersionType  string                     `json:"versionType"`
		HeaderHex    string                     `json:"headerHex"`
		TailHex      string                     `json:"tailHex"`
		Endianness   string                     `json:"endianness"`
		ChecksumAlgo string                     `json:"checksumAlgo"`
		Commands     []protocol.CommandDef      `json:"commands"`
		Template     *protocol.ProtocolTemplate `json:"template,omitempty"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	hexStr := firstNonEmpty(req.RawHex, req.Hex, req.FrameHex)
	if hexStr == "" {
		writeError(w, http.StatusBadRequest, "EMPTY_HEX", "rawHex is required")
		return
	}

	var tpl protocol.ProtocolTemplate
	explicitSelection := false
	if req.Template != nil {
		tpl = protocol.NormalizeTemplate(*req.Template)
		explicitSelection = true
	} else {
		key := firstNonEmpty(req.TemplateID, req.ProtocolID, req.VersionType)
		if key != "" {
			explicitSelection = true
			if found, ok := s.cfg.Registry.Get(key); ok {
				tpl = found
			} else if len(req.Commands) == 0 {
				writeError(w, 400, "TEMPLATE_UNKNOWN", "找不到该模板，请提供完整的预览定义")
				return
			} else {
				tpl.ID = key
				tpl.IsActive = true
			}
		}
		if tpl.ID == "" {
			tpl, _ = s.cfg.Registry.Get(protocol.DefaultTemplate14ID)
		}
		if req.VersionType != "" {
			tpl.VersionType = req.VersionType
			explicitSelection = true
		}
		if req.HeaderHex != "" {
			tpl.HeaderHex = req.HeaderHex
		}
		if req.TailHex != "" {
			tpl.TailHex = req.TailHex
		}
		if req.Endianness != "" {
			tpl.Endianness = req.Endianness
		}
		if req.ChecksumAlgo != "" {
			tpl.ChecksumAlgo = req.ChecksumAlgo
		}
		if req.Commands != nil {
			tpl.Commands = req.Commands
		}
		tpl = protocol.NormalizeTemplate(tpl)
	}

	res := protocol.PreviewHex(tpl, hexStr)
	if !res.Valid && !explicitSelection && (res.AnomalyReason == protocol.AnomalyBadLength || res.AnomalyReason == protocol.AnomalyUnknownCmd) {
		if tpl10, ok := s.cfg.Registry.Get(protocol.Version10Plus4N); ok {
			if alt := protocol.PreviewHex(tpl10, hexStr); alt.Valid {
				res = alt
			}
		}
	}
	frames := []protocol.PreviewResult{}
	if res.Valid {
		frames = append(frames, res)
	}
	writeJSON(w, 200, struct {
		protocol.PreviewResult
		Frames []protocol.PreviewResult `json:"frames"`
	}{res, frames})
}

// --- Controlled No-Code Tables, Dynamic Columns, Policies & Mappings ---

func (s *Server) handleListNoCodeTables(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAuth(w, r, false); !ok {
		return
	}
	tables := s.cfg.Storage.ListNoCodeTables()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"tables": tables,
		"items":  tables,
		"data":   tables,
		"total":  len(tables),
	})
}

func (s *Server) handleCreateNoCodeTable(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	if !user.CanEditSchema() {
		writeError(w, http.StatusForbidden, "NOCODE_EDIT_FORBIDDEN", "当前账号无新建业务表权限")
		return
	}
	var req struct {
		TableName      string                 `json:"tableName"`
		TableNameSnake string                 `json:"table_name"`
		DisplayName    string                 `json:"displayName"`
		DisplaySnake   string                 `json:"display_name"`
		StoragePolicy  *storage.StoragePolicy `json:"storagePolicy,omitempty"`
		Columns        []storage.NoCodeColumn `json:"columns,omitempty"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	tName := firstNonEmpty(req.TableName, req.TableNameSnake)
	dName := firstNonEmpty(req.DisplayName, req.DisplaySnake)
	created, err := s.cfg.Storage.CreateNoCodeTable(r.Context(), tName, dName, req.StoragePolicy, req.Columns)
	if err != nil {
		writeNoCodeError(w, "CREATE_TABLE_FAILED", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":    true,
		"table": created,
		"item":  created,
		"data":  created,
	})
}

func (s *Server) handleAddNoCodeColumn(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	if !user.CanEditSchema() {
		writeError(w, http.StatusForbidden, "NOCODE_EDIT_FORBIDDEN", "当前账号无修改表字段结构权限")
		return
	}
	tableName := r.PathValue("tableName")
	var req struct {
		ColKey          string `json:"colKey"`
		ColKeySnake     string `json:"col_key"`
		DisplayName     string `json:"displayName"`
		DisplaySnake    string `json:"display_name"`
		DataType        string `json:"dataType"`
		DataTypeSnake   string `json:"data_type"`
		Unit            string `json:"unit"`
		SortOrder       int    `json:"sortOrder"`
		TemplateID      string `json:"templateId,omitempty"`
		TemplateIDSnake string `json:"template_id,omitempty"`
		CmdHex          string `json:"cmdHex,omitempty"`
		CmdHexSnake     string `json:"cmd_hex,omitempty"`
		BindFieldKey    string `json:"bindFieldKey,omitempty"`
		SourceFieldKey  string `json:"sourceFieldKey,omitempty"`
		FieldKey        string `json:"fieldKey,omitempty"`
		SyncToLedgerGPS bool   `json:"syncToLedgerGps,omitempty"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}

	var bind *storage.FieldMapping
	if fk := firstNonEmpty(req.BindFieldKey, req.SourceFieldKey, req.FieldKey); fk != "" {
		bind = &storage.FieldMapping{
			TemplateID:      firstNonEmpty(req.TemplateID, req.TemplateIDSnake),
			CmdHex:          firstNonEmpty(req.CmdHex, req.CmdHexSnake),
			FieldKey:        fk,
			SyncToLedgerGPS: req.SyncToLedgerGPS,
		}
	}

	col, err := s.cfg.Storage.AddNoCodeColumn(r.Context(), tableName, storage.NoCodeColumn{
		ColKey:      firstNonEmpty(req.ColKey, req.ColKeySnake),
		DisplayName: firstNonEmpty(req.DisplayName, req.DisplaySnake),
		DataType:    firstNonEmpty(req.DataType, req.DataTypeSnake),
		Unit:        req.Unit,
		SortOrder:   req.SortOrder,
	}, bind)
	if err != nil {
		writeNoCodeError(w, "ADD_COLUMN_FAILED", err)
		return
	}
	tbl, _ := s.cfg.Storage.GetNoCodeTable(tableName)
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":     true,
		"column": col,
		"item":   col,
		"table":  tbl,
	})
}

func (s *Server) handlePatchNoCodeColumn(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	if !user.CanEditSchema() {
		writeError(w, http.StatusForbidden, "NOCODE_EDIT_FORBIDDEN", "当前账号无修改字段元数据权限")
		return
	}
	tableName := r.PathValue("tableName")
	colKey := r.PathValue("colKey")
	var req struct {
		NewColKey     string  `json:"newColKey,omitempty"`
		ColKey        string  `json:"colKey,omitempty"`
		DisplayName   *string `json:"displayName,omitempty"`
		DataType      *string `json:"dataType,omitempty"`
		DataTypeSnake *string `json:"data_type,omitempty"`
		Unit          *string `json:"unit,omitempty"`
		SortOrder     *int    `json:"sortOrder,omitempty"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	dtPtr := req.DataType
	if dtPtr == nil {
		dtPtr = req.DataTypeSnake
	}
	updated, err := s.cfg.Storage.PatchNoCodeColumn(
		r.Context(),
		tableName,
		colKey,
		firstNonEmpty(req.NewColKey, req.ColKey),
		req.DisplayName,
		dtPtr,
		req.Unit,
		req.SortOrder,
	)
	if err != nil {
		writeNoCodeError(w, "PATCH_COLUMN_FAILED", err)
		return
	}
	tbl, _ := s.cfg.Storage.GetNoCodeTable(tableName)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"column": updated,
		"item":   updated,
		"table":  tbl,
	})
}

func (s *Server) handleUpdateTablePolicy(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	if !user.CanEditSchema() {
		writeError(w, http.StatusForbidden, "NOCODE_EDIT_FORBIDDEN", "当前账号无修改存储策略权限")
		return
	}
	tableName := r.PathValue("tableName")
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "READ_BODY_FAILED", err.Error())
		return
	}
	var wrapper struct {
		StoragePolicy json.RawMessage `json:"storagePolicy"`
		Policy        json.RawMessage `json:"policy"`
	}
	if err := json.Unmarshal(raw, &wrapper); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	existing, found := s.cfg.Storage.GetNoCodeTable(tableName)
	if !found {
		writeNoCodeError(w, "UPDATE_POLICY_FAILED", storage.ErrNotFound)
		return
	}
	pol := existing.StoragePolicy
	if wrapper.StoragePolicy != nil {
		raw = wrapper.StoragePolicy
	} else if wrapper.Policy != nil {
		raw = wrapper.Policy
	}
	if err := json.Unmarshal(raw, &pol); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}

	tbl, err := s.cfg.Storage.UpdateStoragePolicy(r.Context(), tableName, pol)
	if err != nil {
		writeNoCodeError(w, "UPDATE_POLICY_FAILED", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"table":         tbl,
		"item":          tbl,
		"storagePolicy": tbl.StoragePolicy,
	})
}

func (s *Server) handleListMappings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAuth(w, r, false); !ok {
		return
	}
	items := s.cfg.Storage.ListMappings()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"mappings": items,
		"items":    items,
		"data":     items,
		"total":    len(items),
	})
}

func (s *Server) handleUpsertMappings(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	if !user.CanEditSchema() {
		writeError(w, http.StatusForbidden, "NOCODE_EDIT_FORBIDDEN", "当前账号无修改协议字段映射权限")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
	if _, tooBig := err.(*http.MaxBytesError); tooBig {
		writeError(w, 413, "MAPPING_TOO_LARGE", "映射内容超过 2 MB")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "READ_BODY_FAILED", err.Error())
		return
	}
	var batch struct {
		Items    []storage.FieldMapping `json:"items"`
		Mappings []storage.FieldMapping `json:"mappings"`
	}
	_ = json.Unmarshal(raw, &batch)

	list := batch.Items
	if len(list) == 0 {
		list = batch.Mappings
	}
	if len(list) > 0 {
		saved := make([]storage.FieldMapping, 0, len(list))
		for _, m := range list {
			item, uErr := s.cfg.Storage.UpsertMapping(r.Context(), m)
			if uErr != nil {
				writeNoCodeError(w, "INVALID_MAPPING", uErr)
				return
			}
			saved = append(saved, item)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"items":    saved,
			"mappings": s.cfg.Storage.ListMappings(),
			"total":    len(saved),
		})
		return
	}

	var single storage.FieldMapping
	if err := json.Unmarshal(raw, &single); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	saved, err := s.cfg.Storage.UpsertMapping(r.Context(), single)
	if err != nil {
		writeNoCodeError(w, "INVALID_MAPPING", err)
		return
	}
	all := s.cfg.Storage.ListMappings()
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":       true,
		"item":     saved,
		"mapping":  saved,
		"mappings": all,
	})
}

func (s *Server) handleDeleteMapping(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	if !user.CanEditSchema() {
		writeError(w, http.StatusForbidden, "NOCODE_EDIT_FORBIDDEN", "当前账号无删除协议字段映射权限")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "numeric id required")
		return
	}
	if err := s.cfg.Storage.DeleteMapping(r.Context(), id); err != nil {
		writeNoCodeError(w, "DELETE_MAPPING_FAILED", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"deletedId": id,
		"mappings":  s.cfg.Storage.ListMappings(),
	})
}

func writeNoCodeError(w http.ResponseWriter, code string, err error) {
	var pgErr *storage.PGError
	switch {
	case errors.Is(err, storage.ErrColumnTypeImmutable):
		writeError(w, http.StatusBadRequest, "UNSUPPORTED_COLUMN_TYPE_CHANGE", err.Error())
	case errors.Is(err, storage.ErrInvalidIdentifier), errors.Is(err, storage.ErrProtectedTable):
		writeError(w, http.StatusBadRequest, code, err.Error())
	case errors.Is(err, storage.ErrDuplicateTable):
		writeError(w, http.StatusConflict, "TABLE_ALREADY_EXISTS", err.Error())
	case errors.Is(err, storage.ErrNotFound):
		writeError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
	case errors.Is(err, storage.ErrDatabaseUnavailable):
		writeError(w, http.StatusServiceUnavailable, "DB_UNAVAILABLE", err.Error())
	case errors.As(err, &pgErr):
		switch pgErr.Code {
		case "42501":
			writeError(w, http.StatusForbidden, "NOCODE_EDIT_FORBIDDEN", pgErr.Message)
		case "22023", "42601", "42939", "42710":
			writeError(w, http.StatusBadRequest, code, pgErr.Message)
		case "42P01":
			writeError(w, http.StatusBadRequest, "UNREGISTERED_TABLE", pgErr.Message)
		case "23505", "42701":
			writeError(w, http.StatusConflict, "CONFLICT", pgErr.Message)
		default:
			writeError(w, http.StatusBadRequest, code, pgErr.Error())
		}
	default:
		writeError(w, http.StatusInternalServerError, code, err.Error())
	}
}

// --- Multi-Table Relational Ledgers (Session-Scoped + PG16 FORCE RLS) ---

func (s *Server) handleListLedger(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	entity := r.PathValue("entity")
	items, err := s.cfg.Storage.ListLedger(r.Context(), user.Account, entity)
	if err != nil {
		status := http.StatusBadRequest
		if s.cfg.Storage.PGEnabled() && !strings.Contains(err.Error(), "unknown ledger entity") {
			status = http.StatusServiceUnavailable
		}
		writeError(w, status, "LIST_LEDGER_FAILED", err.Error())
		return
	}
	resp := map[string]any{
		"ok":               true,
		"account":          user.Account,
		"allowedSiteGroup": user.AllowedSiteGroup,
		"entity":           entity,
		"items":            items,
		"data":             items,
	}
	switch entity {
	case "projects":
		resp["projects"] = items
	case "sites":
		resp["sites"] = items
	case "terminals":
		resp["terminals"] = items
	case "maintenance_records":
		resp["records"] = items
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleCreateLedger(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	entity := r.PathValue("entity")
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "READ_BODY_FAILED", err.Error())
		return
	}
	created, err := s.cfg.Storage.CreateLedger(r.Context(), user.Account, entity, raw)
	if err != nil {
		if errors.Is(err, storage.ErrForbiddenSiteGroup) {
			writeError(w, http.StatusForbidden, "FORBIDDEN_SITE_GROUP", err.Error())
			return
		}
		var pgErr *storage.PGError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			writeError(w, http.StatusConflict, "DUPLICATE_LEDGER_KEY", pgErr.Message)
			return
		}
		writeError(w, http.StatusBadRequest, "CREATE_LEDGER_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":   true,
		"item": created,
		"data": created,
	})
}

func (s *Server) handleUpdateLedger(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	entity := r.PathValue("entity")
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "numeric id required")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "READ_BODY_FAILED", err.Error())
		return
	}
	var updated any
	if r.Method == http.MethodPost {
		updated, err = s.cfg.Storage.ClaimTerminal(r.Context(), user.Account, id, raw)
	} else {
		updated, err = s.cfg.Storage.UpdateLedger(r.Context(), user.Account, entity, id, raw)
	}
	if err != nil {
		switch {
		case errors.Is(err, storage.ErrForbiddenSiteGroup):
			writeError(w, http.StatusForbidden, "FORBIDDEN_SITE_GROUP", err.Error())
		case errors.Is(err, storage.ErrNotFound):
			writeError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
		default:
			writeError(w, http.StatusBadRequest, "UPDATE_LEDGER_FAILED", err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"item": updated,
		"data": updated,
	})
}

func (s *Server) handleDeleteLedger(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	entity := r.PathValue("entity")
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "numeric id required")
		return
	}
	if err := s.cfg.Storage.DeleteLedger(r.Context(), user.Account, entity, id); err != nil {
		switch {
		case errors.Is(err, storage.ErrForbiddenSiteGroup):
			writeError(w, http.StatusForbidden, "FORBIDDEN_SITE_GROUP", err.Error())
		case errors.Is(err, storage.ErrNotFound):
			writeError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
		default:
			writeError(w, http.StatusBadRequest, "DELETE_LEDGER_FAILED", err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"deletedId": id,
	})
}

// --- Uncapped SQL Pagination & Streaming CSV Export (#13, #32) ---

func (s *Server) handleQueryExecute(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	var req storage.QueryRequest
	if r.ContentLength != 0 {
		if err := readJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
	}
	res, err := s.cfg.Storage.ExecuteQuery(r.Context(), user.Account, req)
	if err != nil {
		writeQueryOrExportError(w, "QUERY_FAILED", err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleQueryExport(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	var req storage.QueryRequest
	if r.ContentLength != 0 {
		if err := readJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
	}
	s.streamCSVDownload(w, r, user.Account, req)
}

func (s *Server) handleQueryExportGET(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	pid, _ := strconv.ParseInt(q.Get("projectId"), 10, 64)
	sid, _ := strconv.ParseInt(q.Get("siteId"), 10, 64)
	req := storage.QueryRequest{
		TableName:  firstNonEmpty(q.Get("tableName"), q.Get("table")),
		ProjectID:  pid,
		SiteID:     sid,
		DeviceAddr: q.Get("deviceAddr"),
		StartTime:  q.Get("startTime"),
		EndTime:    q.Get("endTime"),
		Keyword:    q.Get("keyword"),
		AlarmOnly:  strings.EqualFold(q.Get("alarmOnly"), "true") || q.Get("alarmOnly") == "1",
		SortBy:     q.Get("sortBy"),
		SortDir:    q.Get("sortDir"),
	}
	s.streamCSVDownload(w, r, user.Account, req)
}

func (s *Server) streamCSVDownload(w http.ResponseWriter, r *http.Request, account string, req storage.QueryRequest) {
	headersSent := false
	err := s.cfg.Storage.StreamExportCSV(r.Context(), account, req, func(filename string, totalRows int) io.Writer {
		headersSent = true
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
		w.Header().Set("X-Export-Row-Count", strconv.Itoa(totalRows))
		w.Header().Set("X-Export-Account", account)
		w.WriteHeader(http.StatusOK)
		return w
	})
	if err != nil && !headersSent {
		writeQueryOrExportError(w, "EXPORT_FAILED", err)
	}
}

func writeQueryOrExportError(w http.ResponseWriter, code string, err error) {
	switch {
	case errors.Is(err, storage.ErrInvalidIdentifier), errors.Is(err, storage.ErrInvalidQueryTable):
		writeError(w, http.StatusBadRequest, code, err.Error())
	case errors.Is(err, storage.ErrForbiddenSiteGroup):
		writeError(w, http.StatusForbidden, "FORBIDDEN_SITE_GROUP", err.Error())
	case errors.Is(err, storage.ErrDatabaseUnavailable):
		writeError(w, http.StatusServiceUnavailable, "DB_UNAVAILABLE", err.Error())
	default:
		var pgErr *storage.PGError
		if errors.As(err, &pgErr) {
			if pgErr.Code == "42501" {
				writeError(w, http.StatusForbidden, "FORBIDDEN_SITE_GROUP", pgErr.Message)
				return
			}
			writeError(w, http.StatusBadRequest, code, pgErr.Error())
			return
		}
		writeError(w, http.StatusServiceUnavailable, "DB_QUERY_UNAVAILABLE", err.Error())
	}
}

// --- Realtime Snapshots, Rigorous Command Receipts, Anomalies & UI Layouts ---

func (s *Server) handleRealtimeSnapshots(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	terms, sum := s.cfg.Hub.BuildSnapshotFor(user.Account, user.AllowedSiteGroup, auth.IsAdmin(user))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"account":          user.Account,
		"allowedSiteGroup": user.AllowedSiteGroup,
		"timestamp":        time.Now().UTC().Format(time.RFC3339),
		"walPendingCount":  sum.WALBuffered,
		"summary":          sum,
		"snapshots":        terms,
		"items":            terms,
		"terminals":        terms,
		"total":            len(terms),
	})
}

func (s *Server) handleSendCommand(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	var req receipt.SendCommandRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}

	rawAddr := firstNonEmpty(req.DeviceAddr, req.DeviceAddrSnake)
	if rawAddr == "" {
		writeError(w, http.StatusBadRequest, "MISSING_DEVICE_ADDR", "控制请求必须明确指定目标设备地址 deviceAddr")
		return
	}
	if req.AutoRetries != 0 {
		writeError(w, 400, "CAPABILITY_UNSUPPORTED", "当前协议未确认设备端去重能力，禁止自动重发")
		return
	}
	if s.cfg.Storage.PGEnabled() && strings.TrimSpace(req.CommandUID) == "" && req.RetryOfCommandUID == "" && req.RetryCommandUID == "" {
		writeError(w, 400, "MISSING_COMMAND_UID", "请提供唯一请求号")
		return
	}
	devAddr := protocol.NormalizeDeviceAddr(rawAddr)
	req.DeviceAddr = devAddr

	// Enforce RBAC site-group isolation BEFORE touching transport or receipt engine!
	term, exists := s.cfg.Hub.GetTerminal(devAddr)
	if exists && term.ClaimStatus == snapshot.ClaimPending && auth.IsAdmin(user) {
		writeError(w, 409, "TERMINAL_UNCLAIMED", "设备尚未认领，禁止控制")
		return
	}
	if !exists || !user.Grant(term.SiteGroup).CanControl {
		writeError(w, 403, "CONTROL_PERMISSION_FORBIDDEN", "当前账号无权控制该终端")
		return
	}
	if !s.cfg.Storage.TemplatesReady() {
		writeError(w, 503, "TEMPLATES_UNAVAILABLE", "模板状态未知，已暂停控制")
		return
	}
	// Default HTTP wait behavior: wait for live receipt/timeout unless caller requested async (`waitForReceipt: false` or `waitMs < 0`)
	if req.WaitForReceipt != nil && !*req.WaitForReceipt {
		req.WaitMs = -1
	} else if req.WaitMs == 0 {
		if req.TimeoutMs > 0 && req.TimeoutMs < 2500 {
			req.WaitMs = req.TimeoutMs + 60
		} else {
			req.WaitMs = 1500
		}
	}

	// Authoritative operator identity comes EXCLUSIVELY from authenticated server session (#2)!
	cmdLog, err := s.cfg.Receipts.IssueCommand(req, user.Account)
	if err != nil {
		var offErr *receipt.OfflineControlError
		if errors.As(err, &offErr) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"ok":            false,
				"error":         receipt.ErrCodeOfflineBlindControl,
				"code":          receipt.ErrCodeOfflineBlindControl,
				"message":       offErr.Message,
				"deviceAddr":    offErr.DeviceAddr,
				"receiptStatus": receipt.StatusRejectedOffline,
				"receiptLabel":  receipt.LabelRejectedOffline,
				"item":          offErr.Log,
				"command":       offErr.Log,
			})
			return
		}
		var capErr *receipt.CapabilityError
		if errors.As(err, &capErr) {
			writeError(w, http.StatusBadRequest, capErr.Code, capErr.Message)
			return
		}
		var paramErr *receipt.ParamValidationError
		if errors.As(err, &paramErr) {
			status := http.StatusBadRequest
			switch paramErr.Code {
			case "CROSS_SESSION_RETRY_FORBIDDEN", "COMMAND_RETRY_FORBIDDEN", "TEMPLATE_STALE", "DEVICE_COMMAND_IN_FLIGHT", "TERMINAL_UNCLAIMED", "INTERLOCK_PRECONDITION_FAILED", "IDEMPOTENCY_KEY_CONFLICT":
				status = 409
			case "CONTROL_PERMISSION_FORBIDDEN":
				status = 403
			case "COMMAND_PERSISTENCE_UNAVAILABLE":
				status = 503
			}
			writeError(w, status, paramErr.Code, paramErr.Message)
			return
		}
		var sendErr *receipt.TransportSendError
		if errors.As(err, &sendErr) {
			writeJSON(w, http.StatusBadGateway, map[string]any{
				"ok":            false,
				"error":         sendErr.Code,
				"code":          sendErr.Code,
				"message":       sendErr.Message,
				"receiptStatus": sendErr.Log.ReceiptStatus,
				"receiptLabel":  sendErr.Log.ReceiptLabel,
				"item":          sendErr.Log,
				"command":       sendErr.Log,
			})
			return
		}
		writeError(w, http.StatusBadRequest, "SEND_COMMAND_FAILED", err.Error())
		return
	}

	status := http.StatusOK
	if req.WaitForReceipt != nil && !*req.WaitForReceipt && cmdLog.ReceiptStatus == receipt.StatusPending {
		status = http.StatusAccepted
	}
	writeJSON(w, status, map[string]any{
		"ok":            true,
		"commandUid":    cmdLog.CommandUID,
		"deviceAddr":    cmdLog.DeviceAddr,
		"seqId":         cmdLog.SeqID,
		"sessionId":     cmdLog.SessionID,
		"rawHex":        cmdLog.RawHex,
		"receiptStatus": cmdLog.ReceiptStatus,
		"receiptLabel":  cmdLog.ReceiptLabel,
		"retryCount":    cmdLog.RetryCount,
		"issuedBy":      cmdLog.IssuedBy,
		"item":          cmdLog,
		"command":       cmdLog,
	})
}

func (s *Server) handleListCommandLogs(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit = 100
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	filtered, err := s.cfg.Storage.ListCommandLogsFor(r.Context(), user.Account, limit, offset, q.Get("deviceAddr"))
	if err != nil {
		writeError(w, 503, "COMMAND_LOG_UNAVAILABLE", "暂时无法查询指令记录")
		return
	}
	staleCnt := s.cfg.Receipts.StaleReceiptCount()
	if !auth.IsAdmin(user) {
		staleCnt = 0
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                   true,
		"items":                filtered,
		"logs":                 filtered,
		"commands":             filtered,
		"total":                len(filtered),
		"staleSeqRejected":     staleCnt,
		"staleReceiptDiscards": staleCnt,
	})
}

func (s *Server) handleListAnomalies(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 100
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	items, err := s.cfg.Storage.ListAnomaliesFor(r.Context(), user.Account, limit, offset)
	if err != nil {
		writeError(w, 503, "ANOMALY_LOG_UNAVAILABLE", "暂时无法查询异常记录")
		return
	}
	staleCnt := s.cfg.Receipts.StaleReceiptCount()
	if !auth.IsAdmin(user) {
		staleCnt = 0
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                   true,
		"items":                items,
		"anomalies":            items,
		"logs":                 items,
		"total":                len(items),
		"staleSeqRejected":     staleCnt,
		"staleReceiptDiscards": staleCnt,
	})
}

func (s *Server) handleListLayouts(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}

	mode := strings.TrimSpace(r.URL.Query().Get("mode"))
	layoutKey := strings.TrimSpace(r.URL.Query().Get("layoutKey"))
	items, err := s.cfg.Storage.ListLayouts(r.Context(), user, mode)
	if err != nil {
		writeError(w, 503, "LAYOUT_LOAD_FAILED", "无法加载当前组布局")
		return
	}
	if layoutKey != "" {
		filtered := make([]storage.UILayout, 0, 1)
		for _, it := range items {
			if it.LayoutKey == layoutKey {
				filtered = append(filtered, it)
			}
		}
		items = filtered
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"layouts": items,
		"items":   items,
		"data":    items,
		"total":   len(items),
	})
}

func (s *Server) handleSaveLayout(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireAuth(w, r, false)
	if !ok {
		return
	}

	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
	if _, tooBig := err.(*http.MaxBytesError); tooBig {
		writeError(w, 413, "LAYOUT_TOO_LARGE", "页面内容超过 2 MB")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "READ_BODY_FAILED", err.Error())
		return
	}
	var payload struct {
		SiteGroup  string         `json:"siteGroup"`
		IsGlobal   bool           `json:"isGlobal"`
		LayoutKey  string         `json:"layoutKey"`
		LayoutKeyS string         `json:"layout_key"`
		Mode       string         `json:"mode"`
		Title      string         `json:"title"`
		ConfigJSON map[string]any `json:"configJson"`
		ConfigS    map[string]any `json:"config_json"`
		Config     map[string]any `json:"config"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	key := firstNonEmpty(r.PathValue("layoutKey"), payload.LayoutKey, payload.LayoutKeyS)
	cfgMap := payload.ConfigJSON
	if cfgMap == nil {
		cfgMap = payload.ConfigS
	}
	if cfgMap == nil {
		cfgMap = payload.Config
	}
	if cfgMap == nil {
		_ = json.Unmarshal(raw, &cfgMap)
	}
	saved, err := s.cfg.Storage.SaveLayout(r.Context(), user, storage.UILayout{SiteGroup: payload.SiteGroup, IsGlobal: payload.IsGlobal,
		LayoutKey:  key,
		Mode:       payload.Mode,
		Title:      payload.Title,
		ConfigJSON: cfgMap,
	})
	if errors.Is(err, storage.ErrForbiddenSiteGroup) {
		writeError(w, 403, "LAYOUT_FORBIDDEN", "没有该站点组的布局编辑权限")
		return
	}
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, storage.ErrDatabaseUnavailable) {
			status = http.StatusServiceUnavailable
		}
		writeError(w, status, "SAVE_LAYOUT_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"layout": saved,
		"item":   saved,
		"data":   saved,
	})
}

// --- Session-Authenticated 1s Realtime WebSocket (Cookie/Bearer Only, Zero `?token=` Leak, Immediate Revocation!) ---

func (s *Server) handleRealtimeWS(w http.ResponseWriter, r *http.Request) {
	// Strictly disable URL `?token=` leakage in server/proxy logs (#5): accept HttpOnly `iot_session` cookie or Authorization Bearer ONLY.
	user, sessionToken, err := s.cfg.Auth.AuthenticateRequest(r, false)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "WebSocket 连接需携带有效会话 Cookie 或 Authorization Bearer（已禁用 URL ?token= 传参）")
		return
	}
	ws, err := UpgradeWebSocket(w, r)
	if err != nil {
		return
	}
	defer func() { _ = ws.Close() }()

	_, eventCh, unsub := s.cfg.Hub.SubscribeFor(user.Account, user.AllowedSiteGroup, sessionToken, auth.IsAdmin(user), func() {
		_ = ws.CloseWithCode(4401, "session revoked or permissions changed")
	})
	defer unsub()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			op, msg, rErr := ws.ReadMessage()
			if rErr != nil {
				return
			}
			if op == wsOpText && len(msg) > 0 {
				var cmd struct {
					Type string `json:"type"`
				}
				if json.Unmarshal(msg, &cmd) == nil && cmd.Type == "ping" {
					_ = ws.WriteJSON(map[string]any{"type": "pong", "timestamp": time.Now().UTC()})
				}
			}
		}
	}()

	pingTicker := time.NewTicker(25 * time.Second)
	defer pingTicker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-done:
			return
		case <-pingTicker.C:
			if err := ws.WriteFrame(wsOpPing, []byte("hb")); err != nil {
				return
			}
		case evt, ok := <-eventCh:
			if !ok {
				return
			}
			if _, _, err := s.cfg.Auth.AuthenticateRequest(r, false); err != nil {
				_ = ws.CloseWithCode(4401, "session expired")
				return
			}
			if err := ws.WriteJSON(evt); err != nil {
				return
			}
		}
	}
}

// --- Safe Offline Tiles & Static SPA Fallback ---

func (s *Server) handleStaticFallback(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/ws/") {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "API endpoint not found: "+r.URL.Path)
		return
	}

	// Admin-only gateway defense-in-depth gate for /nocobase paths (#5)
	if r.URL.Path == "/nocobase" || strings.HasPrefix(r.URL.Path, "/nocobase/") {
		user, ok := s.requireAuth(w, r, false)
		if !ok {
			return
		}
		if !auth.IsAdmin(user) {
			writeError(w, http.StatusForbidden, "FORBIDDEN_ADMIN_ONLY", "仅全局管理员可访问 NocoBase 控制台")
			return
		}
		writeError(w, http.StatusBadGateway, "NOCOBASE_UPSTREAM_ONLY", "NocoBase 仅应经由受保护反向代理访问")
		return
	}

	// Safe offline raster tile serving: allow ONLY metadata.json, fallback.png, or <z>/<x>/<y>.png (hide .mjs scripts! #32)
	if strings.HasPrefix(r.URL.Path, "/tiles/") {
		s.serveOfflineTile(w, r)
		return
	}

	pubDir := strings.TrimSpace(s.cfg.PublicDir)
	if pubDir != "" {
		if info, err := os.Stat(pubDir); err == nil && info.IsDir() {
			cleanRel := filepath.Clean(strings.TrimPrefix(r.URL.Path, "/"))
			if cleanRel == "." || cleanRel == "" {
				cleanRel = "index.html"
			}
			fullPath := filepath.Join(pubDir, cleanRel)
			if relCheck, rErr := filepath.Rel(pubDir, fullPath); rErr == nil && !strings.HasPrefix(relCheck, "..") {
				if fi, fErr := os.Stat(fullPath); fErr == nil && !fi.IsDir() {
					http.ServeFile(w, r, fullPath)
					return
				}
			}
			indexFile := filepath.Join(pubDir, "index.html")
			if _, iErr := os.Stat(indexFile); iErr == nil {
				http.ServeFile(w, r, indexFile)
				return
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"service":    "iot-gateway",
		"version":    "2.0.2",
		"specStatus": protocol.SpecStatusPendingBoardLock,
		"apiPrefix":  "/api/v1",
		"wsPath":     "/ws/realtime",
		"status":     "running",
	})
}

func (s *Server) serveOfflineTile(w http.ResponseWriter, r *http.Request) {
	tilesDir := strings.TrimSpace(s.cfg.TilesDir)
	if tilesDir == "" && strings.TrimSpace(s.cfg.PublicDir) != "" {
		tilesDir = filepath.Join(s.cfg.PublicDir, "tiles")
	}
	if tilesDir == "" {
		http.NotFound(w, r)
		return
	}
	rel := strings.TrimPrefix(r.URL.Path, "/tiles/")
	if strings.Contains(rel, "..") {
		http.NotFound(w, r)
		return
	}
	if rel == "metadata.json" {
		metaPath := filepath.Join(tilesDir, "metadata.json")
		if fi, err := os.Stat(metaPath); err == nil && !fi.IsDir() {
			w.Header().Set("Cache-Control", "public, max-age=300")
			http.ServeFile(w, r, metaPath)
			return
		}
		http.NotFound(w, r)
		return
	}
	if !validTilePathRe.MatchString(rel) {
		http.NotFound(w, r)
		return
	}
	target := filepath.Join(tilesDir, filepath.FromSlash(rel))
	if fi, err := os.Stat(target); err == nil && !fi.IsDir() {
		if rel == "fallback.png" {
			w.Header().Set("Cache-Control", "public, max-age=60")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=2592000, immutable")
			w.Header().Set("X-Offline-Tile-Source", "local-disk")
		}
		http.ServeFile(w, r, target)
		return
	}
	fallback := filepath.Join(tilesDir, "fallback.png")
	if fi, err := os.Stat(fallback); err == nil && !fi.IsDir() {
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Set("X-Offline-Tile-Fallback", "true")
		http.ServeFile(w, r, fallback)
		return
	}
	http.NotFound(w, r)
}

func corsMiddleware(next http.Handler, cfg Config) http.Handler {
	origins := map[string]bool{}
	for _, v := range strings.Split(cfg.AllowedOrigins, ",") {
		origins[strings.TrimSpace(v)] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin != "" {
			u, err := url.Parse(origin)
			scheme := "http"
			if cfg.Production || r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
				scheme = "https"
			}
			if err != nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") || (!origins[origin] && (!strings.EqualFold(u.Host, r.Host) || u.Scheme != scheme)) {
				writeError(w, 403, "ORIGIN_FORBIDDEN", "不允许来自该来源的请求")
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Requested-With")
		w.Header().Set("Access-Control-Expose-Headers", "Content-Disposition, X-Export-Row-Count, X-Export-Account")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func readJSON(r *http.Request, dst any) error {
	defer func() { _ = r.Body.Close() }()
	dec := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	_ = enc.Encode(payload)
}

func writeError(w http.ResponseWriter, status int, code string, message string) {
	writeJSON(w, status, map[string]any{
		"ok":      false,
		"error":   code,
		"code":    code,
		"message": message,
	})
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
