package auth

import "strings"

// StrongSecret excludes shipped defaults and placeholder values for production.
func StrongSecret(secret string, minBytes int) bool {
	s := strings.ToLower(strings.TrimSpace(secret))
	if len(s) < minBytes || isDefaultDemoPassword(secret) || strings.Count(s, s[:1]) == len(s) {
		return false
	}
	for _, bad := range []string{"iot_migrator_2026", "iot_ingestor_2026", "iot_app_2026", "nocobase_2026", "change_me", "changeme", "change-me", "replace_me", "replace-me", "your_password", "postgres_2026", "admin@2026!", "sitea@2026!", "siteb@2026!"} {
		if strings.Contains(s, bad) {
			return false
		}
	}
	return true
}
