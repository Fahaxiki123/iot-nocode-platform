package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"iot-gateway/internal/api"
	"iot-gateway/internal/protocol"
	"iot-gateway/internal/receipt"
	"iot-gateway/internal/snapshot"
	"iot-gateway/internal/storage"
	"iot-gateway/internal/transport"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)

	httpAddr := envOrDefault("HTTP_ADDR", ":8090")
	ingressAddr := envOrDefault("INGRESS_ADDR", envOrDefault("TCP_UDP_ADDR", ":9100"))
	allowedCIDRs := envOrDefault("ALLOWED_CIDRS", transport.DefaultAllowedCIDRs)
	regToken := strings.TrimSpace(os.Getenv("GATEWAY_REG_TOKEN"))
	publicDir := envOrDefault("PUBLIC_DIR", "/app/public")

	walPath := strings.TrimSpace(os.Getenv("WAL_FILE_PATH"))
	if walPath == "" {
		if walDir := strings.TrimSpace(os.Getenv("WAL_DIR")); walDir != "" {
			walPath = filepath.Join(walDir, "wal_buffer.jsonl")
		} else {
			walPath = filepath.Join("data", "wal_buffer.jsonl")
		}
	}

	offlineSec := envIntOrDefault("TERMINAL_OFFLINE_TIMEOUT_SEC", 30)
	cmdTimeoutMs := envIntOrDefault("COMMAND_TIMEOUT_MS", 5000)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 1. Dual-Protocol Template Registry (10+4N & 14+4N)
	registry := protocol.NewDefaultRegistry()

	// 2. 1-Second Realtime Snapshot Hub (200+ terminals + RBAC site-group broadcaster)
	hub := snapshot.NewHub(time.Duration(offlineSec) * time.Second)

	// 3. Decoupled PostgreSQL 16 + Dynamic No-Code DDL + Local WAL Storage Manager
	pgCfg := storage.ResolvePGConfigFromEnv()
	store, err := storage.NewManager(storage.ManagerConfig{
		PGConfig: pgCfg,
		WALPath:  walPath,
		Registry: registry,
		Hub:      hub,
	})
	if err != nil {
		log.Fatalf("[iot-gateway] failed to initialize WAL/storage manager: %v", err)
	}
	defer store.Close()

	// 4. Controlled Network Security Guard (ALLOWED_CIDRS + optional registration token)
	guard, err := transport.NewSecurityGuard(allowedCIDRs, regToken)
	if err != nil {
		log.Fatalf("[iot-gateway] invalid ALLOWED_CIDRS configuration: %v", err)
	}

	var transportSrv *transport.Server

	// 5. Rigorous Command Receipt Engine & Anti-Blind-Control State Machine
	receipts := receipt.NewEngine(receipt.Config{
		Registry:       registry,
		DefaultTimeout: time.Duration(cmdTimeoutMs) * time.Millisecond,
		LookupTerminal: func(deviceAddr string) receipt.TerminalInfo {
			if snap, ok := hub.GetTerminal(deviceAddr); ok {
				return receipt.TerminalInfo{
					Exists:          true,
					Online:          snap.Online,
					ProtocolVersion: snap.ProtocolVersion,
					TemplateID:      snap.TemplateID,
				}
			}
			return receipt.TerminalInfo{Exists: false, Online: false, ProtocolVersion: protocol.Version14Plus4N}
		},
		SendFrame: func(deviceAddr string, raw []byte) error {
			if transportSrv == nil {
				return nil
			}
			return transportSrv.SendToDevice(deviceAddr, raw)
		},
		OnCommandUpdated: func(cmdLog receipt.CommandLog) {
			store.RecordCommandLog(cmdLog)
			hub.BroadcastReceipt(cmdLog.DeviceAddr, cmdLog)
		},
		OnAnomaly: func(anomaly protocol.FrameAnomalyLog) {
			saved := store.RecordAnomaly(anomaly)
			hub.BroadcastAnomaly(saved)
		},
	})
	store.AttachReceiptEngine(receipts)

	// 6. Dual TCP + UDP Binary Ingress Server (:9100)
	transportSrv = transport.NewServer(transport.Config{
		ListenAddr: ingressAddr,
		Registry:   registry,
		Guard:      guard,
		IsKnown10N: hub.IsKnown10NTerminal,
		OnAnomaly: func(anomaly protocol.FrameAnomalyLog) {
			saved := store.RecordAnomaly(anomaly)
			hub.BroadcastAnomaly(saved)
		},
		OnFrame: func(frame *protocol.DecodedFrame, meta transport.FrameIngressMeta) {
			// Route receipts & 10+4N readback verification first
			wasDedicatedReceipt := receipts.OnIncomingFrame(frame)
			if wasDedicatedReceipt {
				// Refresh terminal online liveness on receipt without polluting telemetry columns
				var uStats *snapshot.UDPStats
				if meta.Transport == "udp" {
					uStats = &snapshot.UDPStats{
						TotalPackets: meta.UDPStats.TotalPackets,
						Duplicates:   meta.UDPStats.Duplicates,
						OutOfOrder:   meta.UDPStats.OutOfOrder,
						LastSeqID:    meta.UDPStats.LastSeqID,
					}
				}
				hub.ApplyTelemetryIngest(
					frame.DeviceAddr, frame.VersionType, frame.TemplateID,
					frame.SeqID, meta.Transport, nil, false, 0, 0, uStats, frame.ReceivedAt,
				)
				return
			}

			// Skip duplicate UDP telemetry packets from double-persisting
			var uStats *snapshot.UDPStats
			if meta.Transport == "udp" {
				uStats = &snapshot.UDPStats{
					TotalPackets: meta.UDPStats.TotalPackets,
					Duplicates:   meta.UDPStats.Duplicates,
					OutOfOrder:   meta.UDPStats.OutOfOrder,
					LastSeqID:    meta.UDPStats.LastSeqID,
				}
				if meta.UDPSeqDuplicate {
					return
				}
			}

			liveSnap := hub.ApplyTelemetryIngest(
				frame.DeviceAddr,
				frame.VersionType,
				frame.TemplateID,
				frame.SeqID,
				meta.Transport,
				frame.Values,
				frame.GPS.HasGPS,
				frame.GPS.WGS84Lon,
				frame.GPS.WGS84Lat,
				uStats,
				frame.ReceivedAt,
			)
			store.ProcessTelemetryFrame(frame, liveSnap)
		},
	})

	store.Start(ctx)
	go hub.Run(ctx)

	if err := transportSrv.Start(ctx); err != nil {
		log.Fatalf("[iot-gateway] failed to bind TCP/UDP ingress %s: %v", ingressAddr, err)
	}

	apiSrv := api.NewServer(api.Config{
		ListenAddr:  httpAddr,
		IngressAddr: ingressAddr,
		PublicDir:   publicDir,
		Registry:    registry,
		Hub:         hub,
		Storage:     store,
		Receipts:    receipts,
		Guard:       guard,
	})
	if err := apiSrv.Start(ctx); err != nil {
		log.Fatalf("[iot-gateway] failed to start HTTP/WS API %s: %v", httpAddr, err)
	}

	log.Printf("[iot-gateway] V1.2 running | HTTP/WS=%s | TCP+UDP=%s | PGConfigured=%v | WAL=%s | AllowedCIDRs=%v",
		httpAddr, ingressAddr, pgCfg.Enabled, walPath, guard.AllowedCIDRs())

	<-ctx.Done()
	log.Printf("[iot-gateway] shutting down cleanly...")
	_ = transportSrv.Close()
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envIntOrDefault(key string, def int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return def
}
