package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"iot-gateway/internal/protocol"
	"iot-gateway/internal/receipt"
	"iot-gateway/internal/snapshot"
	"iot-gateway/internal/storage"
	"iot-gateway/internal/transport"
)

// Config wires all domain engines into the :8090 HTTP/WebSocket API server.
type Config struct {
	ListenAddr  string
	IngressAddr string
	PublicDir   string
	Registry    *protocol.Registry
	Hub         *snapshot.Hub
	Storage     *storage.Manager
	Receipts    *receipt.Engine
	Guard       *transport.SecurityGuard
}

// Server exposes the V1.2 shared /api/v1/* REST endpoints, /ws/realtime WebSocket stream,
// and optional /app/public static SPA fallback.
type Server struct {
	cfg        Config
	httpServer *http.Server
}

// NewServer builds the Go 1.22 ServeMux HTTP & WebSocket server.
func NewServer(cfg Config) *Server {
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = ":8090"
	}
	s := &Server{cfg: cfg}
	mux := http.NewServeMux()
	s.registerRoutes(mux)

	s.httpServer = &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           corsMiddleware(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}
	return s
}

// Handler returns the root HTTP handler (convenient for httptest verification).
func (s *Server) Handler() http.Handler {
	return s.httpServer.Handler
}

// Start runs the HTTP/WS server until Shutdown or error.
func (s *Server) Start(ctx context.Context) error {
	errCh := make(chan error, 1)
	go func() {
		if err := s.httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-time.After(25 * time.Millisecond):
		go func() {
			<-ctx.Done()
			shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = s.httpServer.Shutdown(shutCtx)
		}()
		return nil
	}
}

func (s *Server) registerRoutes(mux *http.ServeMux) {
	// Health
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)

	// Protocol templates & hex previewer
	mux.HandleFunc("GET /api/v1/protocols", s.handleListProtocols)
	mux.HandleFunc("POST /api/v1/protocols", s.handleCreateProtocol)
	mux.HandleFunc("PUT /api/v1/protocols/{id}", s.handleUpdateProtocol)
	mux.HandleFunc("POST /api/v1/protocols/preview", s.handlePreviewProtocol)

	// No-code tables, dynamic columns & decoupled storage policies
	mux.HandleFunc("GET /api/v1/nocode/tables", s.handleListNoCodeTables)
	mux.HandleFunc("POST /api/v1/nocode/tables", s.handleCreateNoCodeTable)
	mux.HandleFunc("POST /api/v1/nocode/tables/{tableName}/columns", s.handleAddNoCodeColumn)
	mux.HandleFunc("PATCH /api/v1/nocode/tables/{tableName}/columns/{colKey}", s.handlePatchNoCodeColumn)
	mux.HandleFunc("PUT /api/v1/nocode/tables/{tableName}/columns/{colKey}", s.handlePatchNoCodeColumn)
	mux.HandleFunc("PUT /api/v1/nocode/tables/{tableName}/policy", s.handleUpdateTablePolicy)

	// Field mappings
	mux.HandleFunc("GET /api/v1/mappings", s.handleListMappings)
	mux.HandleFunc("POST /api/v1/mappings", s.handleUpsertMappings)

	// Multi-table relational ledgers (projects, sites, terminals, maintenance_records)
	mux.HandleFunc("GET /api/v1/ledgers/{entity}", s.handleListLedger)
	mux.HandleFunc("POST /api/v1/ledgers/{entity}", s.handleCreateLedger)
	mux.HandleFunc("PUT /api/v1/ledgers/{entity}/{id}", s.handleUpdateLedger)
	mux.HandleFunc("DELETE /api/v1/ledgers/{entity}/{id}", s.handleDeleteLedger)

	// No-code query & same-criteria UTF-8 BOM CSV/Excel export
	mux.HandleFunc("POST /api/v1/query/execute", s.handleQueryExecute)
	mux.HandleFunc("POST /api/v1/query/export", s.handleQueryExport)
	mux.HandleFunc("GET /api/v1/query/export", s.handleQueryExportGET)

	// Realtime snapshots, command receipts, anomalies, UI layouts
	mux.HandleFunc("GET /api/v1/realtime/snapshots", s.handleRealtimeSnapshots)
	mux.HandleFunc("POST /api/v1/commands/send", s.handleSendCommand)
	mux.HandleFunc("GET /api/v1/commands/logs", s.handleListCommandLogs)
	mux.HandleFunc("GET /api/v1/anomalies", s.handleListAnomalies)
	mux.HandleFunc("GET /api/v1/layouts", s.handleListLayouts)
	mux.HandleFunc("POST /api/v1/layouts", s.handleSaveLayout)

	// 1-Second Realtime WebSocket
	mux.HandleFunc("GET /ws/realtime", s.handleRealtimeWS)

	// Optional static SPA fallback (/app/public)
	mux.HandleFunc("/", s.handleStaticFallback)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	_, sum, _ := s.cfg.Hub.BuildAccountSnapshot("admin")
	var cidrs []string
	if s.cfg.Guard != nil {
		cidrs = s.cfg.Guard.AllowedCIDRs()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"status":           "ok",
		"service":          "iot-gateway",
		"version":          "1.2.0",
		"timestamp":        time.Now().UTC().Format(time.RFC3339),
		"tcpIngress":       s.cfg.IngressAddr,
		"udpIngress":       s.cfg.IngressAddr,
		"dbConnected":      s.cfg.Storage.IsDBConnected(),
		"walBufferedCount": s.cfg.Storage.WALBufferedCount(),
		"onlineTerminals":  sum.Online,
		"offlineTerminals": sum.Offline,
		"alarmTerminals":   sum.Alarm,
		"totalTerminals":   sum.Total,
		"framesPerSec":     sum.FramesPerSec,
		"wsClients":        s.cfg.Hub.SubscriberCount(),
		"allowedCidrs":     cidrs,
	})
}

func (s *Server) handleListProtocols(w http.ResponseWriter, _ *http.Request) {
	items := s.cfg.Registry.List()
	presets := s.cfg.Registry.PresetSamples()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"items":     items,
		"templates": items,
		"presets":   presets,
		"total":     len(items),
	})
}

func (s *Server) handleCreateProtocol(w http.ResponseWriter, r *http.Request) {
	var tpl protocol.ProtocolTemplate
	if err := readJSON(r, &tpl); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if !tpl.IsActive && tpl.ID == "" {
		tpl.IsActive = true
	}
	saved, err := s.cfg.Storage.SaveProtocolTemplate(r.Context(), tpl)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "SAVE_PROTOCOL_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":       true,
		"item":     saved,
		"template": saved,
	})
}

func (s *Server) handleUpdateProtocol(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	var tpl protocol.ProtocolTemplate
	if err := readJSON(r, &tpl); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	tpl.ID = id
	saved, err := s.cfg.Storage.SaveProtocolTemplate(r.Context(), tpl)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "UPDATE_PROTOCOL_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"item":     saved,
		"template": saved,
	})
}

func (s *Server) handlePreviewProtocol(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RawHex       string                     `json:"rawHex"`
		Hex          string                     `json:"hex"`
		FrameHex     string                     `json:"frameHex"`
		TemplateID   string                     `json:"templateId"`
		ProtocolID   string                     `json:"protocolId"`
		VersionType  string                     `json:"versionType"`
		HeaderHex    string                     `json:"headerHex"`
		TailHex      string                     `json:"tailHex"`
		Endianness   string                     `json:"endianness"`
		ChecksumAlgo string                     `json:"checksumAlgo"`
		Commands     []protocol.CommandDef      `json:"commands"`
		Template     *protocol.ProtocolTemplate `json:"template,omitempty"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	hexStr := firstNonEmpty(req.RawHex, req.Hex, req.FrameHex)
	if hexStr == "" {
		writeError(w, http.StatusBadRequest, "EMPTY_HEX", "rawHex is required")
		return
	}

	var tpl protocol.ProtocolTemplate
	explicitSelection := false
	if req.Template != nil {
		tpl = protocol.NormalizeTemplate(*req.Template)
		explicitSelection = true
	} else {
		key := firstNonEmpty(req.TemplateID, req.ProtocolID, req.VersionType)
		if key != "" {
			explicitSelection = true
			if found, ok := s.cfg.Registry.Get(key); ok {
				tpl = found
			}
		}
		if tpl.ID == "" {
			tpl, _ = s.cfg.Registry.Get(protocol.DefaultTemplate14ID)
		}
		if req.VersionType != "" {
			tpl.VersionType = req.VersionType
			explicitSelection = true
		}
		if req.HeaderHex != "" {
			tpl.HeaderHex = req.HeaderHex
		}
		if req.TailHex != "" {
			tpl.TailHex = req.TailHex
		}
		if req.Endianness != "" {
			tpl.Endianness = req.Endianness
		}
		if req.ChecksumAlgo != "" {
			tpl.ChecksumAlgo = req.ChecksumAlgo
		}
		if len(req.Commands) > 0 {
			tpl.Commands = req.Commands
		}
		tpl = protocol.NormalizeTemplate(tpl)
	}

	res := protocol.PreviewHex(tpl, hexStr)
	// Smart auto-detect: if caller did not lock a specific template and 14+4N failed bad_length, test active 10+4N template too.
	if !res.Valid && !explicitSelection && res.AnomalyReason == protocol.AnomalyBadLength {
		if tpl10, ok := s.cfg.Registry.Get(protocol.Version10Plus4N); ok {
			if alt := protocol.PreviewHex(tpl10, hexStr); alt.Valid {
				res = alt
			}
		}
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListNoCodeTables(w http.ResponseWriter, _ *http.Request) {
	tables := s.cfg.Storage.ListNoCodeTables()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"items":  tables,
		"tables": tables,
		"total":  len(tables),
	})
}

func (s *Server) handleCreateNoCodeTable(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TableName     string                 `json:"tableName"`
		DisplayName   string                 `json:"displayName"`
		StoragePolicy *storage.StoragePolicy `json:"storagePolicy,omitempty"`
		Columns       []storage.NoCodeColumn `json:"columns,omitempty"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	created, err := s.cfg.Storage.CreateNoCodeTable(r.Context(), req.TableName, req.DisplayName, req.StoragePolicy, req.Columns)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, storage.ErrInvalidIdentifier) {
			status = http.StatusBadRequest
		}
		writeError(w, status, "CREATE_TABLE_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":    true,
		"item":  created,
		"table": created,
	})
}

func (s *Server) handleAddNoCodeColumn(w http.ResponseWriter, r *http.Request) {
	tableName := r.PathValue("tableName")
	var req struct {
		ColKey         string `json:"colKey"`
		DisplayName    string `json:"displayName"`
		DataType       string `json:"dataType"`
		Unit           string `json:"unit"`
		SortOrder      int    `json:"sortOrder"`
		SourceFieldKey string `json:"sourceFieldKey,omitempty"`
		FieldKey       string `json:"fieldKey,omitempty"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	col, err := s.cfg.Storage.AddNoCodeColumn(r.Context(), tableName, storage.NoCodeColumn{
		ColKey:      req.ColKey,
		DisplayName: req.DisplayName,
		DataType:    req.DataType,
		Unit:        req.Unit,
		SortOrder:   req.SortOrder,
	}, firstNonEmpty(req.SourceFieldKey, req.FieldKey))
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, storage.ErrInvalidIdentifier) {
			status = http.StatusBadRequest
		}
		writeError(w, status, "ADD_COLUMN_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":     true,
		"item":   col,
		"column": col,
	})
}

func (s *Server) handlePatchNoCodeColumn(w http.ResponseWriter, r *http.Request) {
	tableName := r.PathValue("tableName")
	colKey := r.PathValue("colKey")
	var req struct {
		NewColKey   string  `json:"newColKey,omitempty"`
		ColKey      string  `json:"colKey,omitempty"`
		DisplayName *string `json:"displayName,omitempty"`
		Unit        *string `json:"unit,omitempty"`
		SortOrder   *int    `json:"sortOrder,omitempty"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	updated, err := s.cfg.Storage.PatchNoCodeColumn(
		r.Context(),
		tableName,
		colKey,
		firstNonEmpty(req.NewColKey, req.ColKey),
		req.DisplayName,
		req.Unit,
		req.SortOrder,
	)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, storage.ErrInvalidIdentifier) {
			status = http.StatusBadRequest
		} else if errors.Is(err, storage.ErrNotFound) {
			status = http.StatusNotFound
		}
		writeError(w, status, "PATCH_COLUMN_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"item":   updated,
		"column": updated,
	})
}

func (s *Server) handleUpdateTablePolicy(w http.ResponseWriter, r *http.Request) {
	tableName := r.PathValue("tableName")
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "READ_BODY_FAILED", err.Error())
		return
	}
	var wrapper struct {
		StoragePolicy *storage.StoragePolicy `json:"storagePolicy"`
		Policy        *storage.StoragePolicy `json:"policy"`
	}
	_ = json.Unmarshal(raw, &wrapper)

	var pol storage.StoragePolicy
	if wrapper.StoragePolicy != nil {
		pol = *wrapper.StoragePolicy
	} else if wrapper.Policy != nil {
		pol = *wrapper.Policy
	} else if err := json.Unmarshal(raw, &pol); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}

	tbl, err := s.cfg.Storage.UpdateStoragePolicy(r.Context(), tableName, pol)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, storage.ErrNotFound) {
			status = http.StatusNotFound
		} else if errors.Is(err, storage.ErrInvalidIdentifier) {
			status = http.StatusBadRequest
		}
		writeError(w, status, "UPDATE_POLICY_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"item":          tbl,
		"storagePolicy": tbl.StoragePolicy,
	})
}

func (s *Server) handleListMappings(w http.ResponseWriter, _ *http.Request) {
	items := s.cfg.Storage.ListMappings()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"items":    items,
		"mappings": items,
		"total":    len(items),
	})
}

func (s *Server) handleUpsertMappings(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "READ_BODY_FAILED", err.Error())
		return
	}
	var batch struct {
		Items    []storage.FieldMapping `json:"items"`
		Mappings []storage.FieldMapping `json:"mappings"`
	}
	_ = json.Unmarshal(raw, &batch)

	list := batch.Items
	if len(list) == 0 {
		list = batch.Mappings
	}
	if len(list) > 0 {
		saved := make([]storage.FieldMapping, 0, len(list))
		for _, m := range list {
			item, uErr := s.cfg.Storage.UpsertMapping(r.Context(), m)
			if uErr != nil {
				writeError(w, http.StatusBadRequest, "INVALID_MAPPING", uErr.Error())
				return
			}
			saved = append(saved, item)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"items":    saved,
			"mappings": saved,
			"total":    len(saved),
		})
		return
	}

	var single storage.FieldMapping
	if err := json.Unmarshal(raw, &single); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	saved, err := s.cfg.Storage.UpsertMapping(r.Context(), single)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_MAPPING", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":      true,
		"item":    saved,
		"mapping": saved,
	})
}

func (s *Server) handleListLedger(w http.ResponseWriter, r *http.Request) {
	acct := resolveAccount(r)
	entity := r.PathValue("entity")
	items, err := s.cfg.Storage.ListLedger(acct, entity)
	if err != nil {
		writeError(w, http.StatusBadRequest, "UNKNOWN_LEDGER_ENTITY", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"account":          acct,
		"allowedSiteGroup": s.cfg.Hub.AllowedSiteGroup(acct),
		"entity":           entity,
		"items":            items,
		"data":             items,
	})
}

func (s *Server) handleCreateLedger(w http.ResponseWriter, r *http.Request) {
	acct := resolveAccount(r)
	entity := r.PathValue("entity")
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "READ_BODY_FAILED", err.Error())
		return
	}
	created, err := s.cfg.Storage.CreateLedger(r.Context(), acct, entity, raw)
	if err != nil {
		if errors.Is(err, storage.ErrForbiddenSiteGroup) {
			writeError(w, http.StatusForbidden, "FORBIDDEN_SITE_GROUP", err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, "CREATE_LEDGER_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":   true,
		"item": created,
	})
}

func (s *Server) handleUpdateLedger(w http.ResponseWriter, r *http.Request) {
	acct := resolveAccount(r)
	entity := r.PathValue("entity")
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "numeric id required")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "READ_BODY_FAILED", err.Error())
		return
	}
	updated, err := s.cfg.Storage.UpdateLedger(r.Context(), acct, entity, id, raw)
	if err != nil {
		switch {
		case errors.Is(err, storage.ErrForbiddenSiteGroup):
			writeError(w, http.StatusForbidden, "FORBIDDEN_SITE_GROUP", err.Error())
		case errors.Is(err, storage.ErrNotFound):
			writeError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
		default:
			writeError(w, http.StatusBadRequest, "UPDATE_LEDGER_FAILED", err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"item": updated,
	})
}

func (s *Server) handleDeleteLedger(w http.ResponseWriter, r *http.Request) {
	acct := resolveAccount(r)
	entity := r.PathValue("entity")
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "numeric id required")
		return
	}
	if err := s.cfg.Storage.DeleteLedger(r.Context(), acct, entity, id); err != nil {
		switch {
		case errors.Is(err, storage.ErrForbiddenSiteGroup):
			writeError(w, http.StatusForbidden, "FORBIDDEN_SITE_GROUP", err.Error())
		case errors.Is(err, storage.ErrNotFound):
			writeError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
		default:
			writeError(w, http.StatusBadRequest, "DELETE_LEDGER_FAILED", err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"deletedId": id,
	})
}

func (s *Server) handleQueryExecute(w http.ResponseWriter, r *http.Request) {
	acct := resolveAccount(r)
	var req storage.QueryRequest
	if r.ContentLength != 0 {
		if err := readJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
	}
	res, err := s.cfg.Storage.ExecuteQuery(r.Context(), acct, req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "QUERY_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleQueryExport(w http.ResponseWriter, r *http.Request) {
	acct := resolveAccount(r)
	var req storage.QueryRequest
	if r.ContentLength != 0 {
		if err := readJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
	}
	csvBytes, filename, err := s.cfg.Storage.ExportCSV(r.Context(), acct, req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "EXPORT_FAILED", err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(csvBytes)
}

func (s *Server) handleQueryExportGET(w http.ResponseWriter, r *http.Request) {
	acct := resolveAccount(r)
	q := r.URL.Query()
	pid, _ := strconv.ParseInt(q.Get("projectId"), 10, 64)
	sid, _ := strconv.ParseInt(q.Get("siteId"), 10, 64)
	lim, _ := strconv.Atoi(q.Get("limit"))
	req := storage.QueryRequest{
		TableName:  q.Get("tableName"),
		ProjectID:  pid,
		SiteID:     sid,
		DeviceAddr: q.Get("deviceAddr"),
		StartTime:  q.Get("startTime"),
		EndTime:    q.Get("endTime"),
		Keyword:    q.Get("keyword"),
		AlarmOnly:  strings.EqualFold(q.Get("alarmOnly"), "true") || q.Get("alarmOnly") == "1",
		SortBy:     q.Get("sortBy"),
		SortDir:    q.Get("sortDir"),
		Limit:      lim,
	}
	csvBytes, filename, err := s.cfg.Storage.ExportCSV(r.Context(), acct, req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "EXPORT_FAILED", err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(csvBytes)
}

func (s *Server) handleRealtimeSnapshots(w http.ResponseWriter, r *http.Request) {
	acct := resolveAccount(r)
	terms, sum, grp := s.cfg.Hub.BuildAccountSnapshot(acct)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"account":          acct,
		"allowedSiteGroup": grp,
		"timestamp":        time.Now().UTC().Format(time.RFC3339),
		"summary":          sum,
		"items":            terms,
		"terminals":        terms,
		"total":            len(terms),
	})
}

func (s *Server) handleSendCommand(w http.ResponseWriter, r *http.Request) {
	acct := resolveAccount(r)
	var req receipt.SendCommandRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if req.IssuedBy == "" {
		req.IssuedBy = acct
	}

	// Enforce RBAC site-group isolation on control commands!
	devAddr := strings.ToUpper(strings.TrimSpace(req.DeviceAddr))
	if u16, err := protocol.ParseDeviceAddrUint16(devAddr); err == nil && devAddr != "" && len(devAddr) <= 6 {
		devAddr = protocol.FormatDeviceAddr(u16)
	}
	if term, exists := s.cfg.Hub.GetTerminal(devAddr); exists {
		if !s.cfg.Hub.IsSiteGroupAllowed(acct, term.SiteGroup) {
			writeError(w, http.StatusForbidden, "FORBIDDEN_SITE_GROUP", "无权跨站点分组下发远程控制指令")
			return
		}
	}

	cmdLog, err := s.cfg.Receipts.IssueCommand(req)
	if err != nil {
		var offErr *receipt.OfflineControlError
		if errors.As(err, &offErr) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"ok":            false,
				"error":         receipt.ErrCodeOfflineBlindControl,
				"code":          receipt.ErrCodeOfflineBlindControl,
				"message":       offErr.Message,
				"deviceAddr":    offErr.DeviceAddr,
				"receiptStatus": receipt.StatusRejectedOffline,
				"receiptLabel":  receipt.LabelRejectedOffline,
				"item":          offErr.Log,
				"command":       offErr.Log,
			})
			return
		}
		writeError(w, http.StatusBadRequest, "SEND_COMMAND_FAILED", err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"commandUid":    cmdLog.CommandUID,
		"deviceAddr":    cmdLog.DeviceAddr,
		"seqId":         cmdLog.SeqID,
		"rawHex":        cmdLog.RawHex,
		"receiptStatus": cmdLog.ReceiptStatus,
		"receiptLabel":  cmdLog.ReceiptLabel,
		"retryCount":    cmdLog.RetryCount,
		"item":          cmdLog,
		"command":       cmdLog,
	})
}

func (s *Server) handleListCommandLogs(w http.ResponseWriter, r *http.Request) {
	acct := resolveAccount(r)
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit = 100
	}
	rawLogs := s.cfg.Receipts.ListLogs(q.Get("deviceAddr"), limit*2)
	filtered := make([]receipt.CommandLog, 0, len(rawLogs))
	for _, l := range rawLogs {
		if term, exists := s.cfg.Hub.GetTerminal(l.DeviceAddr); exists {
			if !s.cfg.Hub.IsSiteGroupAllowed(acct, term.SiteGroup) {
				continue
			}
		}
		filtered = append(filtered, l)
		if len(filtered) >= limit {
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"items": filtered,
		"logs":  filtered,
		"total": len(filtered),
	})
}

func (s *Server) handleListAnomalies(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items := s.cfg.Storage.ListAnomalies(limit)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"items":            items,
		"anomalies":        items,
		"total":            len(items),
		"staleSeqRejected": s.cfg.Receipts.StaleReceiptCount(),
	})
}

func (s *Server) handleListLayouts(w http.ResponseWriter, r *http.Request) {
	mode := strings.TrimSpace(r.URL.Query().Get("mode"))
	layoutKey := strings.TrimSpace(r.URL.Query().Get("layoutKey"))
	items := s.cfg.Storage.ListLayouts(mode)
	if layoutKey != "" {
		filtered := make([]storage.UILayout, 0, 1)
		for _, it := range items {
			if it.LayoutKey == layoutKey {
				filtered = append(filtered, it)
			}
		}
		items = filtered
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"items":   items,
		"layouts": items,
		"total":   len(items),
	})
}

func (s *Server) handleSaveLayout(w http.ResponseWriter, r *http.Request) {
	var layout storage.UILayout
	if err := readJSON(r, &layout); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	saved, err := s.cfg.Storage.SaveLayout(r.Context(), layout)
	if err != nil {
		writeError(w, http.StatusBadRequest, "SAVE_LAYOUT_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"item":   saved,
		"layout": saved,
	})
}

func (s *Server) handleRealtimeWS(w http.ResponseWriter, r *http.Request) {
	acct := resolveAccount(r)
	ws, err := UpgradeWebSocket(w, r)
	if err != nil {
		return
	}
	defer func() { _ = ws.Close() }()

	subID, eventCh, unsub := s.cfg.Hub.Subscribe(acct)
	defer unsub()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			op, msg, rErr := ws.ReadMessage()
			if rErr != nil {
				return
			}
			if op == wsOpText && len(msg) > 0 {
				var cmd struct {
					Type    string `json:"type"`
					Account string `json:"account"`
				}
				if json.Unmarshal(msg, &cmd) == nil {
					switch cmd.Type {
					case "ping":
						_ = ws.WriteJSON(map[string]any{"type": "pong", "timestamp": time.Now().UTC()})
					case "switch_account":
						if cmd.Account != "" {
							s.cfg.Hub.UpdateSubscriberAccount(subID, cmd.Account)
							terms, sum, grp := s.cfg.Hub.BuildAccountSnapshot(cmd.Account)
							_ = ws.WriteJSON(snapshot.RealtimeEvent{
								Type:             "snapshot_tick",
								Event:            "snapshot_tick",
								Timestamp:        time.Now().UTC(),
								Account:          cmd.Account,
								AllowedSiteGroup: grp,
								Summary:          &sum,
								Terminals:        terms,
							})
						}
					}
				}
			}
		}
	}()

	pingTicker := time.NewTicker(25 * time.Second)
	defer pingTicker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-done:
			return
		case <-pingTicker.C:
			if err := ws.WriteFrame(wsOpPing, []byte("hb")); err != nil {
				return
			}
		case evt, ok := <-eventCh:
			if !ok {
				return
			}
			if err := ws.WriteJSON(evt); err != nil {
				return
			}
		}
	}
}

func (s *Server) handleStaticFallback(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/ws/") {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "API endpoint not found: "+r.URL.Path)
		return
	}
	pubDir := strings.TrimSpace(s.cfg.PublicDir)
	if pubDir != "" {
		if info, err := os.Stat(pubDir); err == nil && info.IsDir() {
			cleanRel := filepath.Clean(strings.TrimPrefix(r.URL.Path, "/"))
			if cleanRel == "." || cleanRel == "" {
				cleanRel = "index.html"
			}
			fullPath := filepath.Join(pubDir, cleanRel)
			if relCheck, rErr := filepath.Rel(pubDir, fullPath); rErr == nil && !strings.HasPrefix(relCheck, "..") {
				if fi, fErr := os.Stat(fullPath); fErr == nil && !fi.IsDir() {
					http.ServeFile(w, r, fullPath)
					return
				}
			}
			indexFile := filepath.Join(pubDir, "index.html")
			if _, iErr := os.Stat(indexFile); iErr == nil {
				http.ServeFile(w, r, indexFile)
				return
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"service":   "iot-gateway",
		"version":   "1.2.0",
		"apiPrefix": "/api/v1",
		"wsPath":    "/ws/realtime",
		"status":    "running",
	})
}

func resolveAccount(r *http.Request) string {
	acct := strings.TrimSpace(r.Header.Get("X-User-Account"))
	if acct == "" {
		acct = strings.TrimSpace(r.URL.Query().Get("account"))
	}
	if acct == "" {
		return "admin"
	}
	return strings.ToLower(acct)
}

func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-User-Account, X-Requested-With")
		w.Header().Set("Access-Control-Expose-Headers", "Content-Disposition")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func readJSON(r *http.Request, dst any) error {
	defer func() { _ = r.Body.Close() }()
	dec := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	_ = enc.Encode(payload)
}

func writeError(w http.ResponseWriter, status int, code string, message string) {
	writeJSON(w, status, map[string]any{
		"ok":      false,
		"error":   code,
		"code":    code,
		"message": message,
	})
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
