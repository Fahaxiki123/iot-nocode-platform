package storage

import (
	"context"
	"errors"
	"fmt"
	"iot-gateway/internal/auth"
	"strings"
	"time"
)

// A single connection holds the whole change. Discard on any uncertain outcome.
func (m *Manager) directoryTx(ctx context.Context, fn func(func(string, ...any) (PGRows, error)) error) error {
	conn, err := m.ddlPG.acquire(ctx)
	if err != nil {
		return err
	}
	done := false
	defer func() {
		if done {
			m.ddlPG.release(conn)
		} else {
			m.ddlPG.discard(conn)
		}
	}()
	query := func(q string, p ...any) (PGRows, error) { return conn.execQuery(ctx, q, p...) }
	if _, err = query("BEGIN"); err != nil {
		return err
	}
	if err = fn(query); err != nil {
		_, _ = query("ROLLBACK")
		return err
	}
	if _, err = query("COMMIT"); err != nil {
		return err
	}
	done = true
	return nil
}

// BootstrapAdmin only provisions an empty directory. A locked account requires
// the explicit local recovery command, never an environment-variable overwrite.
func (m *Manager) BootstrapAdmin(ctx context.Context, secret string, recoverAdmin bool) error {
	if !m.ddlPG.Enabled() {
		return ErrDatabaseUnavailable
	}
	return m.directoryTx(ctx, func(q func(string, ...any) (PGRows, error)) error {
		rows, err := q("SELECT 1 FROM public.iot_schema_meta WHERE id=1 AND init_complete AND schema_version='2.0.2' FOR UPDATE")
		if err != nil {
			return err
		}
		if len(rows.Rows) != 1 {
			return errors.New("请先执行 v2.0.2 数据库升级并检查初始化结果")
		}
		users, err := q("SELECT 1 FROM public.iot_users LIMIT 1")
		if err != nil {
			return err
		}
		if !recoverAdmin && len(users.Rows) != 0 {
			return nil
		}
		if !auth.StrongSecret(secret, 16) {
			return errors.New("首次管理员或恢复口令须至少 16 字节且不能使用示例口令")
		}
		hash, err := auth.HashPassword(secret)
		if err != nil {
			return err
		}
		if _, err = q(`INSERT INTO public.iot_users(account,display_name,role,password_hash,is_active)
      VALUES('admin','平台管理员','global_admin',$1,true)
      ON CONFLICT(account) DO UPDATE SET password_hash=EXCLUDED.password_hash, is_active=true, role='global_admin'`, hash); err != nil {
			return err
		}
		if _, err = q("DELETE FROM public.iot_site_permissions WHERE account='admin'"); err != nil {
			return err
		}
		_, err = q(`INSERT INTO public.iot_site_permissions(account,role,allowed_site_group,can_control,can_edit_nocode,can_manage_assets,can_ack_alarm)
         VALUES('admin','global_admin','ALL',true,true,true,true)`)
		return err
	})
}

func (m *Manager) SyncAuthUsersFromPG(ctx context.Context) error {
	if !m.ddlPG.Enabled() {
		return nil
	}
	m.authSyncMu.Lock()
	defer m.authSyncMu.Unlock()
	rows, err := m.ddlPG.Query(ctx, `SELECT u.id,u.account,u.display_name,u.role,u.password_hash,u.is_active,u.updated_at,
 sp.allowed_site_group,sp.can_control,sp.can_edit_nocode,sp.can_manage_assets,sp.can_ack_alarm
 FROM public.iot_users u LEFT JOIN public.iot_site_permissions sp USING(account)
 ORDER BY u.id,sp.allowed_site_group`)
	if err != nil {
		return err
	}
	users := make([]auth.User, 0, len(rows.Rows))
	perms := map[string]string{}
	for _, r := range rows.MapRows() {
		account := derefStr(r["account"])
		if len(users) == 0 || users[len(users)-1].Account != account {
			ts, _ := parseFlexibleTime(derefStr(r["updated_at"]))
			users = append(users, auth.User{Account: account, ID: derefInt64(r["id"]), DisplayName: derefStr(r["display_name"]), Role: derefStr(r["role"]), PasswordHash: derefStr(r["password_hash"]), IsActive: derefBool(r["is_active"], false), UpdatedAt: ts})
		}
		u := &users[len(users)-1]
		group := derefStr(r["allowed_site_group"])
		if group == "*" {
			group = "ALL"
		}
		if group != "" {
			u.Scopes = append(u.Scopes, auth.Scope{SiteGroup: group, CanControl: derefBool(r["can_control"], false), CanEditNocode: derefBool(r["can_edit_nocode"], false), CanManageAssets: derefBool(r["can_manage_assets"], false), CanAckAlarm: derefBool(r["can_ack_alarm"], false)})
		}
	}
	for i := range users {
		u := &users[i]
		if err := u.NormalizeScopes(); err != nil {
			u.IsActive = false
		}
		if u.IsActive {
			perms[u.Account] = u.AllowedSiteGroup
		}
	}
	m.mu.RLock()
	am := m.auth
	m.mu.RUnlock()
	if am != nil {
		am.ReplaceUsersFromDB(users)
	}
	m.hub.ReplaceAccountPermissions(perms)
	return nil
}

func (m *Manager) SaveAuthUser(ctx context.Context, u auth.User, isCreate bool) (auth.User, error) {
	m.authSyncMu.Lock()
	defer m.authSyncMu.Unlock()
	u.Account = strings.ToLower(strings.TrimSpace(u.Account))
	if ValidateSQLIdentifier(u.Account) != nil || len(u.Account) < 3 {
		return auth.User{}, ErrInvalidIdentifier
	}
	if u.Role == "" {
		u.Role = "site_operator"
	}
	if u.DisplayName == "" {
		u.DisplayName = u.Account
	}
	if err := u.NormalizeScopes(); err != nil {
		return auth.User{}, fmt.Errorf("%w: %v", ErrInvalidIdentifier, err)
	}
	if u.Account == "admin" && !auth.IsAdmin(u) {
		return auth.User{}, ErrForbiddenSiteGroup
	}
	u.UpdatedAt = time.Now().UTC()
	m.mu.RLock()
	am := m.auth
	m.mu.RUnlock()
	var prev auth.User
	if am != nil {
		var exists bool
		prev, exists = am.GetUserWithHash(u.Account)
		if isCreate && exists {
			return auth.User{}, ErrDuplicateAccount
		}
		if !isCreate && !exists {
			return auth.User{}, ErrNotFound
		}
		u.ID = prev.ID
		if u.PasswordHash == "" {
			u.PasswordHash = prev.PasswordHash
		}
	}
	if m.ddlPG.Enabled() {
		if !m.IsDBConnected() {
			return auth.User{}, ErrDatabaseUnavailable
		}
		err := m.directoryTx(ctx, func(q func(string, ...any) (PGRows, error)) error {
			sql := `UPDATE public.iot_users SET display_name=$2,role=$3,password_hash=$4,is_active=$5 WHERE account=$1 RETURNING id`
			if isCreate {
				sql = `INSERT INTO public.iot_users(account,display_name,role,password_hash,is_active) VALUES($1,$2,$3,$4,$5) RETURNING id`
			}
			rows, err := q(sql, u.Account, u.DisplayName, u.Role, u.PasswordHash, u.IsActive)
			if err != nil {
				var pg *PGError
				if errors.As(err, &pg) && pg.Code == "23505" {
					return ErrDuplicateAccount
				}
				return err
			}
			if len(rows.Rows) != 1 {
				return ErrNotFound
			}
			u.ID = derefInt64(rows.Rows[0][0])
			if !isCreate && auth.SameAuthority(prev, u) {
				return nil
			}
			if _, err = q("DELETE FROM public.iot_site_permissions WHERE account=$1", u.Account); err != nil {
				return err
			}
			for _, sc := range u.Scopes {
				if _, err = q(`INSERT INTO public.iot_site_permissions(account,role,allowed_site_group,can_control,can_edit_nocode,can_manage_assets,can_ack_alarm)
    VALUES($1,$2,$3,$4,$5,$6,$7)`, u.Account, u.Role, sc.SiteGroup, sc.CanControl, sc.CanEditNocode, sc.CanManageAssets, sc.CanAckAlarm); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return auth.User{}, err
		}
	}
	group := u.AllowedSiteGroup
	if !u.IsActive {
		group = ""
	}
	m.hub.SetAccountPermissions(map[string]string{u.Account: group})
	if am != nil {
		return am.UpsertUser(u), nil
	}
	u.PasswordHash = ""
	return u, nil
}

func (m *Manager) sessionQuery(sql string, args ...any) (PGRows, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return m.ddlPG.Query(ctx, sql, args...)
}
func (m *Manager) SaveSession(hash string, user auth.User, issued, expires time.Time) error {
	rows, err := m.sessionQuery(`WITH cleanup AS (DELETE FROM public.iot_sessions WHERE expires_at<=NOW())
 INSERT INTO public.iot_sessions(token_hash,account,created_at,expires_at)
 SELECT $1,account,$3,$4 FROM public.iot_users WHERE account=$2 AND is_active AND password_hash=$5 AND role=$6 RETURNING 1`, hash, user.Account, issued, expires, user.PasswordHash, user.Role)
	if err != nil {
		return err
	}
	if len(rows.Rows) != 1 {
		return auth.ErrUnauthenticated
	}
	return nil
}
func (m *Manager) LoadSession(hash string) (auth.Session, error) {
	rows, err := m.sessionQuery("SELECT account,created_at,expires_at FROM public.iot_sessions WHERE token_hash=$1 AND expires_at>NOW()", hash)
	if err != nil {
		return auth.Session{}, err
	}
	if len(rows.Rows) != 1 {
		return auth.Session{}, auth.ErrUnauthenticated
	}
	r := rows.MapRows()[0]
	created, _ := parseFlexibleTime(derefStr(r["created_at"]))
	expires, err := parseFlexibleTime(derefStr(r["expires_at"]))
	return auth.Session{User: auth.User{Account: derefStr(r["account"])}, IssuedAt: created, ExpiresAt: expires}, err
}
func (m *Manager) DeleteAccountSessions(account string) error {
	_, err := m.sessionQuery("DELETE FROM public.iot_sessions WHERE account=$1", account)
	return err
}
func (m *Manager) DeleteSession(hash string) error {
	_, err := m.sessionQuery("DELETE FROM public.iot_sessions WHERE token_hash=$1", hash)
	return err
}
