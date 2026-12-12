package main

import (
	"bufio"
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"iot-gateway/internal/api"
	"iot-gateway/internal/auth"
	"iot-gateway/internal/protocol"
	"iot-gateway/internal/receipt"
	"iot-gateway/internal/snapshot"
	"iot-gateway/internal/storage"
	"iot-gateway/internal/transport"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	resetAdmin := flag.Bool("reset-admin", false, "reset the local administrator using one line from standard input, then exit")
	flag.Parse()

	httpAddr := envOrDefault("HTTP_ADDR", ":8090")
	ingressAddr := envOrDefault("INGRESS_ADDR", envOrDefault("TCP_UDP_ADDR", ":9100"))
	allowedCIDRs := envOrDefault("ALLOWED_CIDRS", transport.DefaultAllowedCIDRs)
	regToken := strings.TrimSpace(os.Getenv("GATEWAY_REG_TOKEN"))
	publicDir := resolveExistingDir(os.Getenv("PUBLIC_DIR"), "/app/public", "../web-portal/dist", "web-portal/dist", "../web-portal/public", "web-portal/public")
	tilesDir := resolveExistingDir(
		os.Getenv("TILES_DIR"),
		filepath.Join(publicDir, "tiles"),
		"../deploy/tiles",
		"deploy/tiles",
		"../web-portal/dist/tiles",
		"web-portal/dist/tiles",
		"../web-portal/public/tiles",
		"web-portal/public/tiles",
		"../deploy/offline-tiles/tiles",
		"deploy/offline-tiles/tiles",
	)

	walPath := strings.TrimSpace(os.Getenv("WAL_FILE_PATH"))
	if walPath == "" {
		if walDir := strings.TrimSpace(os.Getenv("WAL_DIR")); walDir != "" {
			walPath = filepath.Join(walDir, "wal_buffer.jsonl")
		} else {
			walPath = filepath.Join("data", "wal_buffer.jsonl")
		}
	}

	sessionTTLHours := envIntOrDefault("SESSION_TTL_HOURS", 12)
	offlineSec := envIntOrDefault("TERMINAL_OFFLINE_TIMEOUT_SEC", 30)
	cmdTimeoutMs := envIntOrDefault("COMMAND_TIMEOUT_MS", 5000)
	assemblyTimeoutMs := envIntOrDefault("FRAME_ASSEMBLY_TIMEOUT_MS", 500)
	idleReadSec := envIntOrDefault("TCP_IDLE_READ_TIMEOUT_SEC", 120)
	partIntervalMin := envIntOrDefault("PARTITION_MAINT_INTERVAL_MIN", 360)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 1. V2.0.2 Golden Dual-Protocol Template Registry (10+4N & 14+4N)
	registry := protocol.NewDefaultRegistry()

	// 2. Role-Separated PostgreSQL Config & Fail-Closed PBKDF2-SHA256 Authentication Manager (#5)
	pgConfigs := storage.ResolveMultiRolePGConfigsFromEnv()
	pgConfigured := pgConfigs.App.Enabled || pgConfigs.Ingest.Enabled || pgConfigs.Migrator.Enabled
	prodMode := strings.EqualFold(strings.TrimSpace(os.Getenv("APP_ENV")), "production")
	secret := os.Getenv("SESSION_SECRET")
	bootstrap := os.Getenv("BOOTSTRAP_ADMIN_PASSWORD")
	if prodMode {
		if err := checkProduction(pgConfigs, secret, bootstrap); err != nil {
			log.Fatal(err)
		}
	}
	allowDemoCreds := !prodMode
	authMgr := auth.NewManagerWithOptions(auth.ManagerOptions{
		SessionTTL:           time.Duration(sessionTTLHours) * time.Hour,
		EmptyUntilDBSynced:   pgConfigured || prodMode,
		ProductionMode:       prodMode,
		AllowDemoCredentials: allowDemoCreds,
	})

	// 3. 1-Second Realtime Snapshot Hub (200+ terminals + RBAC site-group broadcaster + nullable GPS)
	hub := snapshot.NewHub(time.Duration(offlineSec) * time.Second)

	// 4. Role-Separated PostgreSQL 16 (iot_app / iot_ingestor / iot_migrator) + Controlled No-Code DDL + Durable WAL Manager
	store, err := storage.NewManager(storage.ManagerConfig{
		PGConfigs:         pgConfigs,
		WALPath:           walPath,
		Registry:          registry,
		Hub:               hub,
		Auth:              authMgr,
		PartitionInterval: time.Duration(partIntervalMin) * time.Minute,
	})
	if err != nil {
		log.Fatalf("[iot-gateway] failed to initialize WAL/storage manager: %v", err)
	}
	defer store.Close()
	if *resetAdmin {
		scanner := bufio.NewScanner(os.Stdin)
		if !scanner.Scan() {
			log.Fatal("provide a new administrator password on stdin")
		}
		if err := store.BootstrapAdmin(ctx, scanner.Text(), true); err != nil {
			log.Fatal(err)
		}
		log.Print("Administrator recovered. Previous administrator sessions revoked.")
		return
	}
	if pgConfigured {
		if prodMode || bootstrap != "" {
			if err := store.BootstrapAdmin(ctx, bootstrap, false); err != nil {
				log.Fatal(err)
			}
		}
		if secret != "" {
			if !auth.StrongSecret(secret, 32) {
				log.Fatal("SESSION_SECRET length or strength invalid")
			}
			authMgr.SetSessionStore(store, secret)
		}
	}

	// 5. Controlled Network Security Guard (ALLOWED_CIDRS + optional registration token)
	guard, err := transport.NewSecurityGuard(allowedCIDRs, regToken)
	if err != nil {
		log.Fatalf("[iot-gateway] invalid ALLOWED_CIDRS configuration: %v", err)
	}

	var transportSrv *transport.Server

	// 6. V2.0 Rigorous Command Receipt Engine (Live Session Verification + Capabilities + Paired ACK + Tolerance + Anti-Blind-Control)
	rcfg := receipt.Config{
		RequireTemplateRevision: true,
		CanControl: func(account, addr string) bool {
			u, ok := authMgr.GetUserWithHash(account)
			t, found := hub.GetTerminal(addr)
			return store.TemplatesReady() && ok && found && t.ClaimStatus == snapshot.ClaimClaimed && u.Grant(t.SiteGroup).CanControl
		},
		Registry:       registry,
		DefaultTimeout: time.Duration(cmdTimeoutMs) * time.Millisecond,
		LookupTerminal: func(deviceAddr string) receipt.TerminalInfo {
			snap, ok := hub.GetTerminal(deviceAddr)
			if !ok {
				return receipt.TerminalInfo{Exists: false, Online: false, ProtocolVersion: protocol.Version14Plus4N}
			}
			var activeSessionID string
			hasLiveSession := false
			if transportSrv != nil {
				activeSessionID, hasLiveSession = transportSrv.CurrentSessionID(snap.DeviceAddr)
			}
			return receipt.TerminalInfo{
				Exists:          true,
				Unclaimed:       snap.ClaimStatus != snapshot.ClaimClaimed,
				Online:          snap.DownlinkSessionAvailable && snap.Online && hasLiveSession && activeSessionID != "",
				ActiveSessionID: activeSessionID,
				SiteID:          snap.SiteID,
				ProtocolVersion: snap.ProtocolVersion,
				TemplateID:      snap.TemplateID,
			}
		},
		SendFrameSession: func(deviceAddr string, sessionID string, raw []byte) error {
			if transportSrv == nil {
				return transport.ErrSessionMismatch
			}
			return transportSrv.SendToDeviceSession(deviceAddr, sessionID, raw)
		},
		OnCommandUpdated: func(cmdLog receipt.CommandLog) {
			store.RecordCommandLog(cmdLog)
			hub.BroadcastReceipt(cmdLog.DeviceAddr, cmdLog)
		},
		OnAnomaly: func(anomaly protocol.FrameAnomalyLog) {
			saved := store.RecordAnomaly(anomaly)
			hub.BroadcastAnomaly(saved)
		},
	}
	if pgConfigured {
		rcfg.ReserveCommand = store.ReserveCommand
		rcfg.LookupCommand = store.LookupCommand
	}
	receipts := receipt.NewEngine(rcfg)
	store.AttachReceiptEngine(receipts)

	// 7. Dual TCP + UDP Binary Ingress Server (:9100) with Session Epochs & 500ms Half-Frame Watchdog
	transportSrv = transport.NewServer(transport.Config{
		ListenAddr:           ingressAddr,
		Registry:             registry,
		Guard:                guard,
		LookupDeviceBinding:  hub.LookupDeviceBinding,
		FrameAssemblyTimeout: time.Duration(assemblyTimeoutMs) * time.Millisecond,
		IdleReadTimeout:      time.Duration(idleReadSec) * time.Second,
		OnSessionBroken: func(deviceAddr string, brokenSessionID string) {
			receipts.OnSessionBroken(deviceAddr, brokenSessionID)
			hub.ClearTerminalSession(deviceAddr, brokenSessionID)
		},
		OnAnomaly: func(anomaly protocol.FrameAnomalyLog) {
			saved := store.RecordAnomaly(anomaly)
			hub.BroadcastAnomaly(saved)
		},
		OnFrame: func(frame *protocol.DecodedFrame, meta transport.FrameIngressMeta) {
			if frame == nil || meta.UDPSeqDuplicate || frame.Direction == "downlink" {
				return
			}
			tpl, ok := registry.GetStrict(frame.TemplateID)
			if !ok || !tpl.IsActive || tpl.Revision != frame.TemplateRevision {
				return
			}
			cmd, ok := protocol.FindCommand(tpl, frame.CmdCode)
			if !ok {
				return
			}
			var stats *snapshot.UDPStats
			if meta.Transport == "udp" {
				stats = &snapshot.UDPStats{TotalPackets: meta.UDPStats.TotalPackets, Duplicates: meta.UDPStats.Duplicates, OutOfOrder: meta.UDPStats.OutOfOrder, LastSeqID: meta.UDPStats.LastSeqID}
			}
			if receipts.OnIncomingFrame(frame, meta.SessionID) {
				hub.ApplyFrameIngest(frame, meta.Transport, meta.SessionID, nil, stats, false)
				return
			}
			if frame.Direction != "uplink" {
				return
			}
			projected := store.ProjectMappedAliases(frame.TemplateID, frame.CmdHex, frame.Values)
			liveSnap := hub.ApplyFrameIngest(frame, meta.Transport, meta.SessionID, projected, stats, !cmd.EventOnly)
			if liveSnap.TemplateID != frame.TemplateID || liveSnap.TemplateRevision != frame.TemplateRevision || liveSnap.LastCommAt == nil || !liveSnap.LastCommAt.Equal(frame.ReceivedAt) {
				return
			}
			store.ProcessTelemetryFrame(frame, liveSnap)
		},
	})

	store.Start(ctx)
	if prodMode && (!authMgr.IsDBSynced() || !store.TemplatesReady()) {
		log.Fatal("gateway configuration unavailable, check PG roles and schema")
	}
	go hub.Run(ctx)

	if err := transportSrv.Start(ctx); err != nil {
		log.Fatalf("[iot-gateway] failed to bind TCP/UDP ingress %s: %v", ingressAddr, err)
	}

	apiSrv := api.NewServer(api.Config{
		Production: prodMode, AllowedOrigins: os.Getenv("CORS_ALLOWED_ORIGINS"), NocoBaseEnabled: legacyProbe(ctx, os.Getenv("NOCOBASE_URL")),
		ListenAddr:  httpAddr,
		IngressAddr: ingressAddr,
		PublicDir:   publicDir,
		TilesDir:    tilesDir,
		Auth:        authMgr,
		Registry:    registry,
		Hub:         hub,
		Storage:     store,
		Receipts:    receipts,
		Guard:       guard,
	})
	if err := apiSrv.Start(ctx); err != nil {
		log.Fatalf("[iot-gateway] failed to start HTTP/WS API %s: %v", httpAddr, err)
	}

	log.Printf("[iot-gateway] V2.0.2 running | HTTP/WS=%s | TCP+UDP=%s | PGConfigured=%v (app=%s,ingest=%s,ddl=%s) | FailClosedAuth=%v | ProdMode=%v | WAL=%s | PublicDir=%s | AllowedCIDRs=%v",
		httpAddr, ingressAddr, store.PGEnabled(), pgConfigs.App.User, pgConfigs.Ingest.User, pgConfigs.Migrator.User, pgConfigured || prodMode, prodMode, walPath, publicDir, guard.AllowedCIDRs())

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

func resolveExistingDir(explicit string, candidates ...string) string {
	if clean := strings.TrimSpace(explicit); clean != "" {
		return clean
	}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if fi, err := os.Stat(c); err == nil && fi.IsDir() {
			return c
		}
	}
	if len(candidates) > 0 {
		return candidates[0]
	}
	return ""
}
