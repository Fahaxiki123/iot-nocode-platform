// Command preview runs an isolated, disposable workbench. It never reads
// database credentials, opens a device listener or contacts a remote service.
package main

import (
	"context"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"iot-gateway/internal/api"
	"iot-gateway/internal/auth"
	"iot-gateway/internal/protocol"
	"iot-gateway/internal/receipt"
	"iot-gateway/internal/snapshot"
	"iot-gateway/internal/storage"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
func run() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	root := filepath.Dir(exe)
	dist := filepath.Join(root, "public")
	if _, err := os.Stat(filepath.Join(dist, "index.html")); err != nil {
		return fmt.Errorf("请将程序与 public 和 tiles 文件夹保存在一起: %w", err)
	}
	dir, err := os.MkdirTemp("", "iot-preview-")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	reg := protocol.NewDefaultRegistry()
	hub := snapshot.NewHub(30 * time.Second)
	accounts := auth.NewManager(time.Hour)
	mgr, err := storage.NewManager(storage.ManagerConfig{Registry: reg, Hub: hub, Auth: accounts, WALPath: filepath.Join(dir, "wal.jsonl")})
	if err != nil {
		return err
	}
	defer mgr.Close()
	engine := receipt.NewEngine(receipt.Config{Registry: reg, RequireTemplateRevision: true, CanControl: func(string, string) bool { return false }})
	mgr.AttachReceiptEngine(engine)
	mgr.Start(ctx)
	go hub.Run(ctx)
	go previewReadings(ctx, hub, mgr, reg)
	app := api.NewServer(api.Config{LocalPreview: true, Auth: accounts, Storage: mgr, Receipts: engine, Registry: reg, Hub: hub, PublicDir: dist, TilesDir: filepath.Join(root, "tiles")})
	listener, err := net.Listen("tcp4", "127.0.0.1:18090")
	if err != nil {
		listener, err = net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return err
		}
	}
	defer listener.Close()
	fmt.Printf("本机演示 · 修改仅保存在内存中，关闭即重置，不连接设备。\n请在浏览器打开 http://%s/\n演示账号 admin    演示密码 Admin@2026!\n按 Ctrl+C 停止预览。\n", listener.Addr())
	srv := &http.Server{Handler: app.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() { <-ctx.Done(); _ = srv.Close() }()
	if err := srv.Serve(listener); err != http.ErrServerClosed {
		return err
	}
	return nil
}

// Only original sample devices get a synthetic signal. Custom devices and
// edited templates wait for user input, and no control session is created.
func previewReadings(ctx context.Context, hub *snapshot.Hub, mgr *storage.Manager, reg *protocol.Registry) {
	terms, _ := hub.BuildScopedSnapshot("admin", snapshot.SiteGroupAll)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for n := 0; ; n++ {
		now := time.Now().UTC()
		for i, seed := range terms {
			live, ok := hub.GetTerminal(seed.DeviceAddr)
			if !ok || !seed.Online || seed.ID != live.ID || seed.TemplateID != live.TemplateID {
				continue
			}
			tpl, ok := reg.GetStrict(live.TemplateID)
			if !ok || !tpl.IsActive || tpl.Revision != 1 {
				continue
			}
			phase := float64(n)/9 + float64(i)
			values := map[string]float64{"temperature": 22 + 2*math.Sin(phase), "pressure": .45 + .06*math.Sin(phase*.8), "voltage": 380 + 3*math.Cos(phase), "pump_running": 1}
			cmd := protocol.CmdTelemetryReport14
			if tpl.VersionType == protocol.Version10Plus4N {
				cmd = protocol.CmdLegacyReport4
			} else {
				values["flow_rate"] = 285 + 20*math.Cos(phase*.7)
				values["alarm_code"] = 0
			}
			frame := &protocol.DecodedFrame{TemplateID: tpl.ID, TemplateRevision: tpl.Revision, VersionType: tpl.VersionType, DeviceAddr: seed.DeviceAddr, ReceivedAt: now, Direction: "uplink", Values: values, CmdCode: cmd, CmdHex: protocol.FormatCmdHex(cmd), SeqID: uint16(n + 1)}
			projected := mgr.ProjectMappedAliases(tpl.ID, frame.CmdHex, values)
			latest := hub.ApplyFrameIngest(frame, "preview", "", projected, nil, true)
			mgr.ProcessTelemetryFrame(frame, latest)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
