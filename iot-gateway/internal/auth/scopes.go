package auth

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Scope is one grant. Never combine a write grant from one group with
// visibility in a different group. ALL is exclusive and does not imply admin.
type Scope struct {
	SiteGroup       string `json:"siteGroup"`
	CanControl      bool   `json:"canControl"`
	CanEditNocode   bool   `json:"canEditNocode"`
	CanManageAssets bool   `json:"canManageAssets"`
	CanAckAlarm     bool   `json:"canAckAlarm"`
}

var validGroup = regexp.MustCompile(`^[A-Z0-9_]{2,32}$`)

func (u *User) NormalizeScopes() error {
	if len(u.Scopes) == 0 {
		u.Scopes = []Scope{{u.AllowedSiteGroup, u.CanControl, u.CanEditNocode, u.CanManageAssets, u.CanAckAlarm}}
	}
	u.Scopes = slices.Clone(u.Scopes)
	groups := make([]string, 0, len(u.Scopes))
	for i, sc := range u.Scopes {
		key := strings.ToUpper(strings.TrimSpace(sc.SiteGroup))
		if !validGroup.MatchString(key) || (key == "ALL" && len(u.Scopes) > 1) || slices.Contains(groups, key) {
			return errors.New("请选择有效的站点组，全部范围不得与其他组并选")
		}
		if u.Role == "viewer" {
			sc = Scope{}
		}
		sc.SiteGroup = key
		u.Scopes[i] = sc
		groups = append(groups, key)
	}
	slices.SortFunc(u.Scopes, func(a, b Scope) int { return strings.Compare(a.SiteGroup, b.SiteGroup) })
	slices.Sort(groups)
	u.AllowedSiteGroup = strings.Join(groups, ",")
	if u.Role == "global_admin" && u.AllowedSiteGroup != "ALL" {
		return errors.New("全局管理员需为全部站点")
	}
	// A legacy client may only consume these flags in the single-group case.
	u.CanControl, u.CanEditNocode, u.CanManageAssets, u.CanAckAlarm = false, false, false, false
	if len(u.Scopes) == 1 {
		s := u.Scopes[0]
		u.CanControl = s.CanControl
		u.CanEditNocode = s.CanEditNocode
		u.CanManageAssets = s.CanManageAssets
		u.CanAckAlarm = s.CanAckAlarm
	}
	return nil
}
func (u User) Grant(group string) Scope {
	if group == "" || !u.IsActive || u.Role == "viewer" {
		return Scope{}
	}
	for _, sc := range u.Scopes {
		if sc.SiteGroup == "ALL" || strings.EqualFold(sc.SiteGroup, group) {
			return sc
		}
	}
	return Scope{}
}
func (u User) CanEditSchema() bool { return u.Grant("ALL").CanEditNocode }
func SameAuthority(a, b User) bool {
	return a.IsActive == b.IsActive && a.Role == b.Role && a.PasswordHash == b.PasswordHash && slices.Equal(a.Scopes, b.Scopes)
}

// SessionStore never receives a raw session credential.
type SessionStore interface {
	SaveSession(hash string, user User, issued, expires time.Time) error
	LoadSession(hash string) (Session, error)
	DeleteSession(hash string) error
	DeleteAccountSessions(account string) error
}

func (m *Manager) SetSessionStore(db SessionStore, secret string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.db = db
	m.sessionKey = []byte(secret)
}
func ValidSiteGroup(group string) bool { return validGroup.MatchString(group) }
