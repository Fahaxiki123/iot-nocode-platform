package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	SessionCookieName  = "iot_session"
	DefaultPBKDF2Iters = 120000
	DefaultSessionTTL  = 12 * time.Hour
)

var (
	ErrUnauthenticated             = errors.New("unauthenticated: valid server session required")
	ErrInvalidCredentials          = errors.New("invalid account or password")
	ErrAccountDisabled             = errors.New("account is disabled")
	ErrForbidden                   = errors.New("forbidden: insufficient permissions")
	ErrAuthBackendUnavailable      = errors.New("auth store unavailable: waiting for PostgreSQL user directory sync")
	ErrDemoPasswordForbiddenInProd = errors.New("demo password rotation required in production mode")
)

// ManagerOptions controls fail-closed cold-start and production password guards.
type ManagerOptions struct {
	SessionTTL           time.Duration
	EmptyUntilDBSynced   bool
	ProductionMode       bool
	AllowDemoCredentials bool
}

// User represents an operator account in public.iot_users joined with public.iot_site_permissions.
type User struct {
	Scopes           []Scope   `json:"scopes"`
	CanManageAssets  bool      `json:"canManageAssets"`
	CanAckAlarm      bool      `json:"canAckAlarm"`
	ID               int64     `json:"id"`
	Account          string    `json:"account"`
	DisplayName      string    `json:"displayName"`
	Role             string    `json:"role"`
	AllowedSiteGroup string    `json:"allowedSiteGroup"` // "ALL" | "SITE_GROUP_A" | "SITE_GROUP_B"
	CanControl       bool      `json:"canControl"`
	CanEditNocode    bool      `json:"canEditNocode"`
	IsActive         bool      `json:"isActive"`
	PasswordHash     string    `json:"-"`
	UpdatedAt        time.Time `json:"updatedAt"`
}

// Session represents an authenticated server-side session.
type Session struct {
	Token     string    `json:"token"`
	User      User      `json:"user"`
	IssuedAt  time.Time `json:"issuedAt"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// HashPassword encodes plain using pbkdf2_sha256$120000$<salt_hex>$<dk_32byte_hex>.
func HashPassword(plain string) (string, error) {
	if len(plain) < 6 {
		return "", errors.New("password must be at least 6 characters")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk := pbkdf2HMACSHA256([]byte(plain), salt, DefaultPBKDF2Iters, 32)
	return fmt.Sprintf("pbkdf2_sha256$%d$%s$%s",
		DefaultPBKDF2Iters,
		hex.EncodeToString(salt),
		hex.EncodeToString(dk),
	), nil
}

// VerifyPassword checks plain against pbkdf2_sha256$<iter>$<salt_hex>$<dk_32byte_hex> in constant time.
func VerifyPassword(plain string, encodedHash string) bool {
	parts := strings.Split(strings.TrimSpace(encodedHash), "$")
	if len(parts) != 4 || parts[0] != "pbkdf2_sha256" {
		return false
	}
	iters, err := strconv.Atoi(parts[1])
	if err != nil || iters < 1000 || iters > 5000000 {
		return false
	}
	saltBytes, err := hex.DecodeString(parts[2])
	if err != nil || len(saltBytes) == 0 {
		return false
	}
	expectedDK, err := hex.DecodeString(parts[3])
	if err != nil || len(expectedDK) == 0 {
		return false
	}
	actualDK := pbkdf2HMACSHA256([]byte(plain), saltBytes, iters, len(expectedDK))
	return hmac.Equal(actualDK, expectedDK)
}

func pbkdf2HMACSHA256(password, salt []byte, iter, keyLen int) []byte {
	numBlocks := (keyLen + sha256.Size - 1) / sha256.Size
	out := make([]byte, 0, numBlocks*sha256.Size)
	var blockIdx [4]byte
	for block := 1; block <= numBlocks; block++ {
		binary.BigEndian.PutUint32(blockIdx[:], uint32(block))
		mac := hmac.New(sha256.New, password)
		mac.Write(salt)
		mac.Write(blockIdx[:])
		u := mac.Sum(nil)
		t := make([]byte, len(u))
		copy(t, u)
		for i := 1; i < iter; i++ {
			mac.Reset()
			mac.Write(u)
			u = mac.Sum(u[:0])
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}

// DefaultSeedUsers builds the 3 canonical V2.0 accounts (Admin@2026!, SiteA@2026!, SiteB@2026!) for standalone/unit-test bootstrap.
func DefaultSeedUsers() []User {
	now := time.Now().UTC()
	adminHash, _ := HashPasswordWithFixedSalt("Admin@2026!", "76323030696f7461646d696e73616c74")
	siteAHash, _ := HashPasswordWithFixedSalt("SiteA@2026!", "76323030696f74736974656173616c74")
	siteBHash, _ := HashPasswordWithFixedSalt("SiteB@2026!", "76323030696f74736974656273616c74")
	return []User{
		{
			ID:               1,
			Account:          "admin",
			DisplayName:      "全局系统管理员（全部站点）",
			Role:             "global_admin",
			AllowedSiteGroup: "ALL",
			CanControl:       true,
			CanEditNocode:    true,
			IsActive:         true,
			PasswordHash:     adminHash,
			UpdatedAt:        now,
		},
		{
			ID:               2,
			Account:          "operator_site_a",
			DisplayName:      "一区站点运维专员（仅 SITE_GROUP_A）",
			Role:             "site_a_operator",
			AllowedSiteGroup: "SITE_GROUP_A",
			CanControl:       true,
			CanEditNocode:    false,
			IsActive:         true,
			PasswordHash:     siteAHash,
			UpdatedAt:        now,
		},
		{
			ID:               3,
			Account:          "operator_site_b",
			DisplayName:      "二区站点运维专员（仅 SITE_GROUP_B）",
			Role:             "site_b_operator",
			AllowedSiteGroup: "SITE_GROUP_B",
			CanControl:       true,
			CanEditNocode:    false,
			IsActive:         true,
			PasswordHash:     siteBHash,
			UpdatedAt:        now,
		},
	}
}

// HashPasswordWithFixedSalt produces a deterministic PBKDF2-SHA256 hash for reproducible seeds/tests.
func HashPasswordWithFixedSalt(plain string, saltHex string) (string, error) {
	salt, err := hex.DecodeString(saltHex)
	if err != nil {
		return "", err
	}
	dk := pbkdf2HMACSHA256([]byte(plain), salt, DefaultPBKDF2Iters, 32)
	return fmt.Sprintf("pbkdf2_sha256$%d$%s$%s",
		DefaultPBKDF2Iters,
		hex.EncodeToString(salt),
		hex.EncodeToString(dk),
	), nil
}

// Manager manages operator accounts and cryptographically random server-side sessions.
type Manager struct {
	db                   SessionStore
	sessionKey           []byte
	mu                   sync.RWMutex
	users                map[string]User // lower(account) -> User
	order                []string
	nextUserID           int64
	sessions             map[string]Session // token -> Session
	sessionTTL           time.Duration
	emptyUntilDBSynced   bool
	dbSynced             bool
	productionMode       bool
	allowDemoCredentials bool
	onAccountRevoked     func(account string)
	onSessionRevoked     func(token string)
}

// NewManager creates an auth & session manager seeded with the 3 V2.0 bootstrap users (standalone/unit-test mode).
func NewManager(ttl time.Duration) *Manager {
	return NewManagerWithOptions(ManagerOptions{
		SessionTTL:           ttl,
		EmptyUntilDBSynced:   false,
		ProductionMode:       false,
		AllowDemoCredentials: true,
	})
}

// NewManagerWithOptions creates a Manager with explicit fail-closed and production credential settings.
func NewManagerWithOptions(opts ManagerOptions) *Manager {
	ttl := opts.SessionTTL
	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}
	m := &Manager{
		users:                make(map[string]User),
		sessions:             make(map[string]Session),
		sessionTTL:           ttl,
		emptyUntilDBSynced:   opts.EmptyUntilDBSynced,
		dbSynced:             !opts.EmptyUntilDBSynced,
		productionMode:       opts.ProductionMode,
		allowDemoCredentials: opts.AllowDemoCredentials,
	}
	if !opts.EmptyUntilDBSynced {
		for _, u := range DefaultSeedUsers() {
			u.CanManageAssets = true
			u.CanAckAlarm = true
			m.upsertUserLocked(u)
		}
	}
	return m
}

// SetRevocationHooks registers callbacks fired immediately when a session or account is revoked (e.g. closing active WS sockets).
func (m *Manager) SetRevocationHooks(onSession func(token string), onAccount func(account string)) {
	m.mu.Lock()
	m.onSessionRevoked = onSession
	m.onAccountRevoked = onAccount
	m.mu.Unlock()
}

// IsDBSynced reports whether authoritative user credentials have been loaded (or standalone bootstrap is active).
func (m *Manager) IsDBSynced() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.dbSynced
}

func isDefaultDemoPassword(plain string) bool {
	switch plain {
	case "Admin@2026!", "SiteA@2026!", "SiteB@2026!":
		return true
	default:
		return false
	}
}

// ReplaceUsersFromDB replaces the in-memory user directory with authoritative rows from public.iot_users + iot_site_permissions,
// revoking sessions of disabled, deleted, or privilege/scope-changed users immediately.
func (m *Manager) ReplaceUsersFromDB(users []User) {
	m.mu.Lock()
	prevUsers := m.users
	m.users = make(map[string]User, len(users))
	m.order = make([]string, 0, len(users))
	m.nextUserID = 0
	for _, u := range users {
		m.upsertUserLocked(u)
	}
	m.dbSynced = true

	revokedAccounts := make(map[string]struct{})
	for acct, prev := range prevUsers {
		if u, ok := m.users[acct]; !ok || !SameAuthority(prev, u) {
			revokedAccounts[acct] = struct{}{}
		}
	}
	for tok, sess := range m.sessions {
		acctKey := strings.ToLower(sess.User.Account)
		u, exists := m.users[acctKey]
		prev, hadPrev := prevUsers[acctKey]
		scopeOrCredChanged := hadPrev && !SameAuthority(prev, u)
		if !exists || !u.IsActive || scopeOrCredChanged {
			delete(m.sessions, tok)
			revokedAccounts[acctKey] = struct{}{}
			continue
		}
		sess.User = sanitizeUser(u)
		m.sessions[tok] = sess
	}
	if m.db != nil {
		for acct := range revokedAccounts {
			_ = m.db.DeleteAccountSessions(acct)
		}
	}
	hook := m.onAccountRevoked
	m.mu.Unlock()

	if hook != nil {
		for acct := range revokedAccounts {
			hook(acct)
		}
	}
}

// Login verifies account + password and issues a new 32-byte random hex session token.
func (m *Manager) Login(account string, password string) (Session, error) {
	key := strings.ToLower(strings.TrimSpace(account))
	if key == "" || password == "" {
		return Session{}, ErrInvalidCredentials
	}
	m.mu.RLock()
	synced := m.dbSynced
	failClosed := m.emptyUntilDBSynced
	prodMode := m.productionMode
	allowDemo := m.allowDemoCredentials
	user, exists := m.users[key]
	m.mu.RUnlock()

	if failClosed && !synced {
		return Session{}, ErrAuthBackendUnavailable
	}
	if !exists || !VerifyPassword(password, user.PasswordHash) {
		return Session{}, ErrInvalidCredentials
	}
	if !user.IsActive {
		return Session{}, ErrAccountDisabled
	}
	if prodMode && !allowDemo && isDefaultDemoPassword(password) {
		return Session{}, ErrDemoPasswordForbiddenInProd
	}

	rawTok := make([]byte, 32)
	if _, err := rand.Read(rawTok); err != nil {
		return Session{}, err
	}
	token := hex.EncodeToString(rawTok)
	now := time.Now().UTC()
	sess := Session{
		Token:     token,
		User:      sanitizeUser(user),
		IssuedAt:  now,
		ExpiresAt: now.Add(m.sessionTTL),
	}

	m.mu.Lock()
	if fresh, ok := m.users[key]; !ok || !SameAuthority(user, fresh) {
		m.mu.Unlock()
		return Session{}, ErrInvalidCredentials
	}
	if m.db != nil {
		if err := m.db.SaveSession(m.tokenHash(token), user, now, sess.ExpiresAt); err != nil {
			m.mu.Unlock()
			return Session{}, ErrAuthBackendUnavailable
		}
	}
	m.sweepExpiredLocked(now)
	m.sessions[token] = sess
	m.mu.Unlock()
	return sess, nil
}

// Logout revokes a session token and notifies any revocation hook (e.g. closing active WebSocket connections).
func (m *Manager) Logout(token string) error {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return nil
	}
	m.mu.Lock()
	var err error
	if m.db != nil {
		err = m.db.DeleteSession(m.tokenHash(tok))
	}
	delete(m.sessions, tok)
	hook := m.onSessionRevoked
	m.mu.Unlock()
	if hook != nil {
		hook(tok)
	}
	return err
}

// RevokeAccountSessions immediately invalidates every active session belonging to account.
func (m *Manager) RevokeAccountSessions(account string) []string {
	key := strings.ToLower(strings.TrimSpace(account))
	if key == "" {
		return nil
	}
	m.mu.Lock()
	if m.db != nil {
		_ = m.db.DeleteAccountSessions(key)
	}
	var revoked []string
	for tok, sess := range m.sessions {
		if strings.EqualFold(sess.User.Account, key) {
			delete(m.sessions, tok)
			revoked = append(revoked, tok)
		}
	}
	hook := m.onAccountRevoked
	m.mu.Unlock()
	if hook != nil {
		hook(key)
	}
	return revoked
}

// AuthenticateRequest extracts the session token from Cookie `iot_session`, `Authorization: Bearer <token>`,
// or `?token=` (for WebSocket handshake). NEVER trusts X-User-Account or ?account=!
func (m *Manager) AuthenticateRequest(r *http.Request, allowQueryToken bool) (User, string, error) {
	tok := ExtractToken(r, allowQueryToken)
	if tok == "" {
		return User{}, "", ErrUnauthenticated
	}
	now := time.Now().UTC()

	m.mu.RLock()
	sess, ok := m.sessions[tok]
	if m.db != nil && len(tok) == 64 {
		var err error
		sess, err = m.db.LoadSession(m.tokenHash(tok))
		ok = err == nil && sess.User.Account != ""
	}
	if !ok {
		m.mu.RUnlock()
		return User{}, "", ErrUnauthenticated
	}
	if now.After(sess.ExpiresAt) {
		m.mu.RUnlock()
		m.Logout(tok)
		return User{}, "", ErrUnauthenticated
	}
	u, userExists := m.users[strings.ToLower(sess.User.Account)]
	m.mu.RUnlock()

	if !userExists || !u.IsActive {
		m.Logout(tok)
		return User{}, "", ErrUnauthenticated
	}
	return sanitizeUser(u), tok, nil
}

// ExtractToken reads iot_session cookie, Bearer header, or optional ?token= query param.
func ExtractToken(r *http.Request, allowQueryToken bool) string {
	if c, err := r.Cookie(SessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		return strings.TrimSpace(c.Value)
	}
	authHdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authHdr) > 7 && strings.EqualFold(authHdr[:7], "Bearer ") {
		return strings.TrimSpace(authHdr[7:])
	}
	if allowQueryToken {
		if qt := strings.TrimSpace(r.URL.Query().Get("token")); qt != "" {
			return qt
		}
	}
	return ""
}

// ListUsers returns all users (without password hashes) in deterministic order.
func (m *Manager) ListUsers() []User {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]User, 0, len(m.order))
	for _, k := range m.order {
		if u, ok := m.users[k]; ok {
			out = append(out, sanitizeUser(u))
		}
	}
	return out
}

// UpsertUser creates or updates a user in memory and immediately revokes live sessions when disabled or scope/credentials change.
func (m *Manager) UpsertUser(u User) User {
	m.mu.Lock()
	key := strings.ToLower(strings.TrimSpace(u.Account))
	prev, existed := m.users[key]
	saved := m.upsertUserLocked(u)

	mustRevoke := !saved.IsActive || (existed && !SameAuthority(prev, saved))
	if mustRevoke && m.db != nil {
		_ = m.db.DeleteAccountSessions(key)
	}
	for tok, sess := range m.sessions {
		if strings.EqualFold(sess.User.Account, saved.Account) {
			if mustRevoke {
				delete(m.sessions, tok)
			} else {
				sess.User = sanitizeUser(saved)
				m.sessions[tok] = sess
			}
		}
	}
	hook := m.onAccountRevoked
	m.mu.Unlock()

	if mustRevoke && hook != nil {
		hook(saved.Account)
	}
	return sanitizeUser(saved)
}

// GetUserWithHash returns the full User including PasswordHash for updates.
func (m *Manager) GetUserWithHash(account string) (User, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	u, ok := m.users[strings.ToLower(strings.TrimSpace(account))]
	u.Scopes = append([]Scope(nil), u.Scopes...)
	return u, ok
}

// IsAdmin checks whether u holds global admin privileges.
func IsAdmin(u User) bool {
	return u.IsActive && u.Role == "global_admin" && u.AllowedSiteGroup == "ALL"
}

func (m *Manager) tokenHash(token string) string {
	mac := hmac.New(sha256.New, m.sessionKey)
	mac.Write([]byte(token))
	return hex.EncodeToString(mac.Sum(nil))
}

func (m *Manager) upsertUserLocked(u User) User {
	key := strings.ToLower(strings.TrimSpace(u.Account))
	u.Account = key
	if err := u.NormalizeScopes(); err != nil {
		u.IsActive = false
		u.Scopes = nil
		u.AllowedSiteGroup = ""
	}
	if u.Role == "" {
		u.Role = "site_operator"
	}
	if u.DisplayName == "" {
		u.DisplayName = u.Account
	}
	if u.UpdatedAt.IsZero() {
		u.UpdatedAt = time.Now().UTC()
	}
	if existing, exists := m.users[key]; exists {
		if u.ID == 0 {
			u.ID = existing.ID
		}
		if u.PasswordHash == "" {
			u.PasswordHash = existing.PasswordHash
		}
	} else {
		if u.ID == 0 {
			m.nextUserID++
			u.ID = m.nextUserID
		}
		m.order = append(m.order, key)
	}
	if u.ID > m.nextUserID {
		m.nextUserID = u.ID
	}
	m.users[key] = u
	return u
}

func (m *Manager) sweepExpiredLocked(now time.Time) {
	for tok, s := range m.sessions {
		if now.After(s.ExpiresAt) {
			delete(m.sessions, tok)
		}
	}
}

func sanitizeUser(u User) User {
	cp := u
	cp.PasswordHash = ""
	cp.Scopes = append([]Scope(nil), u.Scopes...)
	return cp
}
