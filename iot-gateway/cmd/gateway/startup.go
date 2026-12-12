package main

import (
	"context"
	"errors"
	"iot-gateway/internal/auth"
	"iot-gateway/internal/storage"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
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

// Legacy service discovery never blocks the gateway's readiness check.
func legacyProbe(ctx context.Context, base string) func() bool {
	var enabled atomic.Bool
	if base != "" {
		go func() {
			client := http.Client{Timeout: 1500 * time.Millisecond, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			ticker := time.NewTicker(10 * time.Second)
			defer ticker.Stop()
			for {
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/nocobase/", nil)
				if err != nil {
					return
				}
				resp, err := client.Do(req)
				enabled.Store(err == nil && resp.StatusCode >= 200 && resp.StatusCode < 400)
				if resp != nil {
					resp.Body.Close()
				}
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
