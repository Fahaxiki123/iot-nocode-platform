package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"iot-gateway/internal/auth"
	"iot-gateway/internal/storage"
)

func checkProduction(cfg storage.MultiRolePGConfigs, secret, bootstrap string) error {
	if !auth.StrongSecret(secret, 32) {
		return errors.New("SESSION_SECRET 必须配置至少 32 字节的独立密钥")
	}
	if bootstrap != "" && !auth.StrongSecret(bootstrap, 16) {
		return errors.New("请更换 BOOTSTRAP_ADMIN_PASSWORD 示例或弱口令")
	}
	for expected, role := range map[string]storage.PGConfig{"iot_app": cfg.App, "iot_ingestor": cfg.Ingest, "iot_migrator": cfg.Migrator} {
		if !role.Enabled || role.User != expected || !auth.StrongSecret(role.Password, 16) {
			return errors.New("请检查生产数据库角色及独立口令配置: " + expected)
		}
	}
	return nil
}

// The static page is served by nginx even while the application is starting.
func legacyReady(ctx context.Context, client *http.Client, base string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/nocobase/api/__health_check", nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32))
	return err == nil && len(body) < 32 && strings.TrimSpace(string(body)) == "ok"
}

// Legacy service discovery never blocks the gateway's readiness check.
func legacyProbe(ctx context.Context, base string) func() bool {
	var enabled atomic.Bool
	if base != "" {
		go func() {
			client := http.Client{Timeout: 1500 * time.Millisecond, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			ticker := time.NewTicker(10 * time.Second)
			defer ticker.Stop()
			for {
				enabled.Store(legacyReady(ctx, &client, base))
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		}()
	}
	return enabled.Load
}
