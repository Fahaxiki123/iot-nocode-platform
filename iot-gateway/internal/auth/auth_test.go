package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestPBKDF2DatabaseSeedHashCompatibilityAndSessionIsolation verifies Review Finding #2 & #16:
// 1) Pure Go PBKDF2-HMAC-SHA256 verifies the exact hashes seeded in db/init/04_seed_demo.sql (Admin@2026!, SiteA@2026!, SiteB@2026!).
// 2) Forged X-User-Account headers and ?account= query params are 100% ignored without a valid random server session token.
// 3) Disabling an account immediately revokes all active sessions for that account.
func TestPBKDF2DatabaseSeedHashCompatibilityAndSessionIsolation(t *testing.T) {
	// Exact PBKDF2-SHA256 hashes from db/init/04_seed_demo.sql
	dbAdminHash := "pbkdf2_sha256$120000$73616c745f696f745f61646d696e5f31$d9b2ac48d7a3af1abadb326a22af9fdec54d0bd1e755d3192a04af8adda49ce9"
	dbSiteAHash := "pbkdf2_sha256$120000$73616c745f696f745f73697465615f32$c3a37213d050cd27c5c470656dc6897b67831ea0c86f90e81aacfcb07e28cd1b"
	dbSiteBHash := "pbkdf2_sha256$120000$73616c745f696f745f73697465625f33$86c43461ea06d81242aeca3bd0776ff927c805bea0feffb02465736434909bd6"

	if !VerifyPassword("Admin@2026!", dbAdminHash) {
		t.Fatal("failed to verify 04_seed_demo.sql admin PBKDF2 hash")
	}
	if !VerifyPassword("SiteA@2026!", dbSiteAHash) {
		t.Fatal("failed to verify 04_seed_demo.sql operator_site_a PBKDF2 hash")
	}
	if !VerifyPassword("SiteB@2026!", dbSiteBHash) {
		t.Fatal("failed to verify 04_seed_demo.sql operator_site_b PBKDF2 hash")
	}
	if VerifyPassword("WrongPass123!", dbAdminHash) {
		t.Fatal("wrong password must not verify")
	}

	mgr := NewManager(time.Hour)

	// Forged X-User-Account without session MUST fail authentication!
	forgedReq := httptest.NewRequest(http.MethodGet, "/api/v1/realtime/snapshots?account=admin", nil)
	forgedReq.Header.Set("X-User-Account", "admin")
	if _, _, err := mgr.AuthenticateRequest(forgedReq, true); err == nil {
		t.Fatal("forged X-User-Account/?account= without valid session token must be rejected")
	}

	// Valid login issues 64-hex-char session token
	sess, err := mgr.Login("operator_site_a", "SiteA@2026!")
	if err != nil || len(sess.Token) != 64 {
		t.Fatalf("expected 64-char hex session token, got tok=%q err=%v", sess.Token, err)
	}

	// Authenticate via Cookie even when caller attempts to spoof X-User-Account: admin
	authedReq := httptest.NewRequest(http.MethodGet, "/api/v1/realtime/snapshots?account=admin", nil)
	authedReq.Header.Set("X-User-Account", "admin")
	authedReq.AddCookie(&http.Cookie{Name: SessionCookieName, Value: sess.Token})
	u, _, err := mgr.AuthenticateRequest(authedReq, false)
	if err != nil || u.Account != "operator_site_a" || u.AllowedSiteGroup != "SITE_GROUP_A" {
		t.Fatalf("expected session identity operator_site_a/SITE_GROUP_A, got user=%+v err=%v", u, err)
	}

	// Disabling user immediately revokes live session
	disabled, _ := mgr.GetUserWithHash("operator_site_a")
	disabled.IsActive = false
	mgr.UpsertUser(disabled)
	if _, _, err := mgr.AuthenticateRequest(authedReq, false); err == nil {
		t.Fatal("expected disabled account session to be revoked immediately")
	}
}
