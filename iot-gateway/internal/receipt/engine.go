package receipt

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"iot-gateway/internal/protocol"
)

const (
	ErrCodeOfflineBlindControl = "TERMINAL_OFFLINE_BLIND_CONTROL_FORBIDDEN"

	StatusRejectedOffline  = "rejected_offline"
	StatusPending          = "pending"
	StatusAppliedConfirmed = "applied_confirmed"
	StatusVerifiedReadback = "verified_readback"
	StatusUnknownOrTimeout = "unknown_or_timeout"

	LabelRejectedOffline  = "终端离线 · 禁止盲控"
	LabelPending14N       = "等待同号回执"
	LabelPending10N       = "等待读回核对"
	LabelAppliedConfirmed = "已生效"
	LabelVerifiedReadback = "当前值已核对"
	LabelUnknownOrTimeout = "本次执行未知 / 超时"
)

// OfflineControlError is returned (HTTP 409) when attempting to control an offline terminal.
type OfflineControlError struct {
	DeviceAddr string     `json:"deviceAddr"`
	Code       string     `json:"code"`
	Message    string     `json:"message"`
	Log        CommandLog `json:"commandLog"`
}

func (e *OfflineControlError) Error() string {
	return fmt.Sprintf("%s: terminal %s is offline; blind control forbidden", e.Code, e.DeviceAddr)
}

// CommandLog mirrors the PostgreSQL command_logs audit table and JSON API response.
type CommandLog struct {
	ID                int64          `json:"id"`
	CommandUID        string         `json:"commandUid"`
	DeviceAddr        string         `json:"deviceAddr"`
	ProtocolVersion   string         `json:"protocolVersion"`
	TemplateID        string         `json:"templateId,omitempty"`
	CmdHex            string         `json:"cmdHex"`
	SeqID             uint16         `json:"seqId"`
	ActionLabel       string         `json:"actionLabel"`
	PayloadJSON       map[string]any `json:"payloadJson"`
	RawHex            string         `json:"rawHex"`
	ReceiptStatus     string         `json:"receiptStatus"`
	ReceiptLabel      string         `json:"receiptLabel"`
	RetryCount        int            `json:"retryCount"`
	DuplicateReceipts int            `json:"duplicateReceipts,omitempty"`
	IssuedBy          string         `json:"issuedBy"`
	IssuedAt          time.Time      `json:"issuedAt"`
	ConfirmedAt       *time.Time     `json:"confirmedAt,omitempty"`
	Detail            string         `json:"detail,omitempty"`
}

// SendCommandRequest specifies a control/parameter-set command from the Web UI or REST API.
type SendCommandRequest struct {
	CommandUID            string         `json:"commandUid,omitempty"`
	RetryOfCommandUID     string         `json:"retryOfCommandUid,omitempty"`
	DeviceAddr            string         `json:"deviceAddr"`
	ProtocolVersion       string         `json:"protocolVersion,omitempty"` // "14+4N" | "10+4N"
	TemplateID            string         `json:"templateId,omitempty"`
	CmdHex                string         `json:"cmdHex,omitempty"` // default 0x0201 (14+4N) or 0x1002 (10+4N)
	ActionLabel           string         `json:"actionLabel,omitempty"`
	SlotValues            []float64      `json:"slotValues,omitempty"`
	Payload               map[string]any `json:"payload,omitempty"`
	TargetField           string         `json:"targetField,omitempty"`   // used for 10+4N readback verification
	ExpectedValue         *float64       `json:"expectedValue,omitempty"` // used for 10+4N readback verification
	FailOnFirstMismatch10 bool           `json:"failOnFirstMismatch10,omitempty"`
	SimulateTimeout       bool           `json:"simulateTimeout,omitempty"`
	TimeoutMs             int            `json:"timeoutMs,omitempty"`
	AutoRetries           int            `json:"autoRetries,omitempty"`
	RetryIntervalMs       int            `json:"retryIntervalMs,omitempty"`
	WaitMs                int            `json:"waitMs,omitempty"`
	IssuedBy              string         `json:"issuedBy,omitempty"`
}

type trackedCommand struct {
	log                   CommandLog
	rawFrame              []byte
	targetField           string
	hasExpected           bool
	expectedValue         float64
	failOnFirstMismatch10 bool
	timeoutTimer          *time.Timer
	stopRetryCh           chan struct{}
	doneCh                chan struct{}
	doneOnce              sync.Once
}

func (tc *trackedCommand) markDone() {
	tc.doneOnce.Do(func() {
		if tc.timeoutTimer != nil {
			tc.timeoutTimer.Stop()
		}
		if tc.stopRetryCh != nil {
			close(tc.stopRetryCh)
		}
		close(tc.doneCh)
	})
}

// TerminalInfo supplies online status and protocol binding for a target terminal.
type TerminalInfo struct {
	Exists          bool
	Online          bool
	ProtocolVersion string
	TemplateID      string
}

// Config wires dependencies into the command receipt state machine.
type Config struct {
	Registry         *protocol.Registry
	DefaultTimeout   time.Duration
	LookupTerminal   func(deviceAddr string) TerminalInfo
	SendFrame        func(deviceAddr string, raw []byte) error
	OnCommandUpdated func(log CommandLog)
	OnAnomaly        func(anomaly protocol.FrameAnomalyLog)
}

// Engine manages SeqID allocation, same-SeqID retries, stale receipt rejection,
// 10+4N readback verification, and offline anti-blind-control enforcement.
type Engine struct {
	cfg Config

	mu                sync.Mutex
	nextID            int64
	nextSeq           uint16
	byUID             map[string]*trackedCommand
	byDeviceSeq       map[string]*trackedCommand // key: "0001#102"
	activeByDevice    map[string]*trackedCommand // key: "0001" -> latest pending command
	history           []string                   // ordered commandUIDs (newest last, capped)
	maxHistory        int
	staleReceiptCount uint64
}

// NewEngine creates a new command receipt state machine.
func NewEngine(cfg Config) *Engine {
	if cfg.Registry == nil {
		cfg.Registry = protocol.NewDefaultRegistry()
	}
	if cfg.DefaultTimeout <= 0 {
		cfg.DefaultTimeout = 5 * time.Second
	}
	return &Engine{
		cfg:            cfg,
		nextID:         1,
		nextSeq:        1,
		byUID:          make(map[string]*trackedCommand),
		byDeviceSeq:    make(map[string]*trackedCommand),
		activeByDevice: make(map[string]*trackedCommand),
		maxHistory:     1000,
	}
}

// SeedLogs restores persisted command audit logs from storage on startup.
func (e *Engine) SeedLogs(logs []CommandLog) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, l := range logs {
		if l.ID >= e.nextID {
			e.nextID = l.ID + 1
		}
		if l.SeqID >= e.nextSeq && l.SeqID < 65000 {
			e.nextSeq = l.SeqID + 1
		}
		if l.CommandUID == "" {
			l.CommandUID = fmt.Sprintf("cmd-seed-%d", l.ID)
		}
		if _, exists := e.byUID[l.CommandUID]; exists {
			continue
		}
		tc := &trackedCommand{
			log:    l,
			doneCh: make(chan struct{}),
		}
		close(tc.doneCh)
		e.byUID[l.CommandUID] = tc
		e.history = append(e.history, l.CommandUID)
	}
}

// IssueCommand validates terminal online status, encodes the binary command frame,
// sends/retries with idempotent SeqID, and returns the current CommandLog (or OfflineControlError).
func (e *Engine) IssueCommand(req SendCommandRequest) (CommandLog, error) {
	devAddr := normalizeDeviceAddr(req.DeviceAddr)
	if devAddr == "" {
		return CommandLog{}, errors.New("deviceAddr is required")
	}
	issuedBy := strings.TrimSpace(req.IssuedBy)
	if issuedBy == "" {
		issuedBy = "admin"
	}
	actionLabel := strings.TrimSpace(req.ActionLabel)
	if actionLabel == "" {
		actionLabel = "远程控制下发"
	}

	var tInfo TerminalInfo
	if e.cfg.LookupTerminal != nil {
		tInfo = e.cfg.LookupTerminal(devAddr)
	} else {
		tInfo = TerminalInfo{Exists: true, Online: true, ProtocolVersion: protocol.Version14Plus4N}
	}

	protoVer := strings.TrimSpace(req.ProtocolVersion)
	if protoVer == "" {
		protoVer = tInfo.ProtocolVersion
	}
	if protoVer != protocol.Version10Plus4N {
		protoVer = protocol.Version14Plus4N
	}

	// 1. MANDATORY ANTI-BLIND-CONTROL GUARD: reject immediately with 409 if offline!
	if !tInfo.Online {
		now := time.Now().UTC()
		e.mu.Lock()
		id := e.nextID
		e.nextID++
		uid := req.CommandUID
		if uid == "" {
			uid = fmt.Sprintf("cmd-%d-%d", now.UnixMilli(), id)
		}
		rejLog := CommandLog{
			ID:              id,
			CommandUID:      uid,
			DeviceAddr:      devAddr,
			ProtocolVersion: protoVer,
			TemplateID:      req.TemplateID,
			CmdHex:          defaultCmdHex(req.CmdHex, protoVer),
			SeqID:           0,
			ActionLabel:     actionLabel,
			PayloadJSON:     buildPayloadMap(req),
			RawHex:          "",
			ReceiptStatus:   StatusRejectedOffline,
			ReceiptLabel:    LabelRejectedOffline,
			RetryCount:      0,
			IssuedBy:        issuedBy,
			IssuedAt:        now,
			Detail:          "终端当前处于离线状态，已执行防盲控强制拦截",
		}
		tc := &trackedCommand{log: rejLog, doneCh: make(chan struct{})}
		close(tc.doneCh)
		e.recordLocked(tc)
		e.mu.Unlock()

		e.notifyUpdated(rejLog)
		return rejLog, &OfflineControlError{
			DeviceAddr: devAddr,
			Code:       ErrCodeOfflineBlindControl,
			Message:    "终端离线，禁止盲控下发指令",
			Log:        rejLog,
		}
	}

	// 2. Check if this is an explicit same-SeqID retry of an existing 14+4N command!
	retryTargetUID := strings.TrimSpace(req.RetryOfCommandUID)
	if retryTargetUID == "" && req.CommandUID != "" {
		retryTargetUID = strings.TrimSpace(req.CommandUID)
	}
	if retryTargetUID != "" {
		e.mu.Lock()
		if existing, ok := e.byUID[retryTargetUID]; ok && existing.log.DeviceAddr == devAddr && existing.log.ProtocolVersion == protocol.Version14Plus4N && existing.log.SeqID > 0 {
			existing.log.RetryCount++
			rawCopy := make([]byte, len(existing.rawFrame))
			copy(rawCopy, existing.rawFrame)
			logSnapshot := cloneLog(existing.log)
			doneCh := existing.doneCh
			isPending := existing.log.ReceiptStatus == StatusPending
			e.mu.Unlock()

			if len(rawCopy) > 0 && e.cfg.SendFrame != nil {
				_ = e.cfg.SendFrame(devAddr, rawCopy)
			}
			e.notifyUpdated(logSnapshot)

			if isPending {
				waitDur := resolveWaitDuration(req.WaitMs)
				if waitDur > 0 {
					select {
					case <-doneCh:
					case <-time.After(waitDur):
					}
				}
			}
			return e.GetCommand(retryTargetUID), nil
		}
		e.mu.Unlock()
	}

	// 3. Resolve protocol template and encode binary command frame.
	tplKey := req.TemplateID
	if tplKey == "" {
		tplKey = tInfo.TemplateID
	}
	if tplKey == "" {
		tplKey = protoVer
	}
	tpl, ok := e.cfg.Registry.Get(tplKey)
	if !ok {
		tpl = protocol.DefaultTemplates()[0]
	}
	if tpl.VersionType != protoVer {
		if alt, okAlt := e.cfg.Registry.Get(protoVer); okAlt {
			tpl = alt
		} else {
			tpl.VersionType = protoVer
		}
	}

	cmdHexStr := defaultCmdHex(req.CmdHex, protoVer)
	cmdCode, err := protocol.ParseUint16Hex(cmdHexStr)
	if err != nil {
		if protoVer == protocol.Version10Plus4N {
			cmdCode = protocol.CmdLegacyControl
		} else {
			cmdCode = protocol.CmdControlDownlink
		}
	}
	addrUint16, err := protocol.ParseDeviceAddrUint16(devAddr)
	if err != nil {
		return CommandLog{}, err
	}

	slots, targetField, hasExp, expVal := extractSlotsAndReadback(req)

	timeoutDur := e.cfg.DefaultTimeout
	if req.TimeoutMs > 0 {
		timeoutDur = time.Duration(req.TimeoutMs) * time.Millisecond
	}

	e.mu.Lock()
	id := e.nextID
	e.nextID++

	var seqID uint16
	pendingLabel := LabelPending10N
	if protoVer == protocol.Version14Plus4N {
		seqID = e.allocSeqLocked()
		pendingLabel = LabelPending14N
	}

	rawBytes, encErr := protocol.EncodeFrame(tpl, addrUint16, cmdCode, seqID, slots)
	if encErr != nil {
		e.mu.Unlock()
		return CommandLog{}, encErr
	}

	now := time.Now().UTC()
	uid := strings.TrimSpace(req.CommandUID)
	if uid == "" {
		uid = fmt.Sprintf("cmd-%d-%d", now.UnixMilli(), id)
	}

	// If an earlier command on this device is still pending, supersede it cleanly so stale receipts for it
	// can never affect the new command or resurrect superseded state.
	var superseded *CommandLog
	if prev, hasPrev := e.activeByDevice[devAddr]; hasPrev && prev.log.ReceiptStatus == StatusPending {
		prev.log.ReceiptStatus = StatusUnknownOrTimeout
		prev.log.ReceiptLabel = LabelUnknownOrTimeout
		prev.log.Detail = fmt.Sprintf("已被新指令 %s (SeqID=%d) 覆盖，旧结果置为未知/超时", uid, seqID)
		prev.markDone()
		cp := cloneLog(prev.log)
		superseded = &cp
	}

	cmdLog := CommandLog{
		ID:              id,
		CommandUID:      uid,
		DeviceAddr:      devAddr,
		ProtocolVersion: protoVer,
		TemplateID:      tpl.ID,
		CmdHex:          protocol.FormatCmdHex(cmdCode),
		SeqID:           seqID,
		ActionLabel:     actionLabel,
		PayloadJSON:     buildPayloadMap(req),
		RawHex:          protocol.FormatHexSpaced(rawBytes),
		ReceiptStatus:   StatusPending,
		ReceiptLabel:    pendingLabel,
		RetryCount:      0,
		IssuedBy:        issuedBy,
		IssuedAt:        now,
	}

	tc := &trackedCommand{
		log:                   cmdLog,
		rawFrame:              rawBytes,
		targetField:           targetField,
		hasExpected:           hasExp,
		expectedValue:         expVal,
		failOnFirstMismatch10: req.FailOnFirstMismatch10,
		stopRetryCh:           make(chan struct{}),
		doneCh:                make(chan struct{}),
	}
	tc.timeoutTimer = time.AfterFunc(timeoutDur, func() {
		e.onCommandTimeout(uid)
	})

	e.recordLocked(tc)
	e.activeByDevice[devAddr] = tc
	if seqID > 0 {
		e.byDeviceSeq[deviceSeqKey(devAddr, seqID)] = tc
	}
	e.mu.Unlock()

	if superseded != nil {
		e.notifyUpdated(*superseded)
	}

	if req.SimulateTimeout {
		e.onCommandTimeout(uid)
		return e.GetCommand(uid), nil
	}

	if e.cfg.SendFrame != nil {
		if sendErr := e.cfg.SendFrame(devAddr, rawBytes); sendErr != nil {
			e.mu.Lock()
			tc.log.Detail = fmt.Sprintf("下发传输提示: %v (等待链路回执或超时)", sendErr)
			cmdLog = cloneLog(tc.log)
			e.mu.Unlock()
		}
	}
	e.notifyUpdated(cmdLog)

	// Optional automatic same-SeqID retry loop for 14+4N
	if protoVer == protocol.Version14Plus4N && req.AutoRetries > 0 {
		retryInterval := 400 * time.Millisecond
		if req.RetryIntervalMs > 0 {
			retryInterval = time.Duration(req.RetryIntervalMs) * time.Millisecond
		}
		go e.runAutoRetries(uid, req.AutoRetries, retryInterval)
	}

	// Short non-blocking wait window so fast localhost/LAN TCP receipts return confirmed immediately in HTTP response!
	waitDur := resolveWaitDuration(req.WaitMs)
	if waitDur > 0 {
		select {
		case <-tc.doneCh:
		case <-time.After(waitDur):
		}
	}

	return e.GetCommand(uid), nil
}

// ResendSameSeq explicitly re-transmits an existing 14+4N command reusing its exact SeqID.
func (e *Engine) ResendSameSeq(commandUID string) (CommandLog, error) {
	e.mu.Lock()
	tc, ok := e.byUID[commandUID]
	if !ok {
		e.mu.Unlock()
		return CommandLog{}, fmt.Errorf("unknown commandUid %q", commandUID)
	}
	tc.log.RetryCount++
	devAddr := tc.log.DeviceAddr
	rawCopy := make([]byte, len(tc.rawFrame))
	copy(rawCopy, tc.rawFrame)
	snap := cloneLog(tc.log)
	e.mu.Unlock()

	if len(rawCopy) > 0 && e.cfg.SendFrame != nil {
		_ = e.cfg.SendFrame(devAddr, rawCopy)
	}
	e.notifyUpdated(snap)
	return snap, nil
}

// OnIncomingFrame processes uplink 14+4N receipts and 10+4N readback telemetry frames.
// Returns true if the frame was a dedicated command receipt frame.
func (e *Engine) OnIncomingFrame(frame *protocol.DecodedFrame) bool {
	if frame == nil {
		return false
	}
	devAddr := normalizeDeviceAddr(frame.DeviceAddr)

	if frame.VersionType == protocol.Version10Plus4N {
		e.verify10NReadback(devAddr, frame)
		return frame.IsReceipt
	}

	// 14+4N: check if frame is a receipt either by Cmd flag or by matching an issued (devAddr, SeqID) command when Cmd is receipt/control echo.
	isReceipt := frame.IsReceipt
	if !isReceipt && frame.SeqID > 0 {
		e.mu.Lock()
		_, knownIssued := e.byDeviceSeq[deviceSeqKey(devAddr, frame.SeqID)]
		e.mu.Unlock()
		if knownIssued && frame.CmdCode != protocol.CmdTelemetryReport {
			isReceipt = true
		}
	}
	if !isReceipt {
		return false
	}

	e.handle14NReceipt(devAddr, frame)
	return true
}

func (e *Engine) handle14NReceipt(devAddr string, frame *protocol.DecodedFrame) {
	now := time.Now().UTC()
	e.mu.Lock()
	active := e.activeByDevice[devAddr]

	// Case 1: Active command matches incoming SeqID (> 0)
	if frame.SeqID > 0 && active != nil && active.log.ProtocolVersion == protocol.Version14Plus4N && active.log.SeqID == frame.SeqID {
		if active.log.ReceiptStatus == StatusPending {
			// Check optional exec_code slot (0 = success; non-zero = terminal reported execution error)
			if execCode, hasExec := frame.Values["exec_code"]; hasExec && execCode != 0 {
				active.log.ReceiptStatus = StatusUnknownOrTimeout
				active.log.ReceiptLabel = LabelUnknownOrTimeout
				active.log.Detail = fmt.Sprintf("终端返回执行错误码 exec_code=%.0f", execCode)
				active.markDone()
				snap := cloneLog(active.log)
				e.mu.Unlock()
				e.notifyUpdated(snap)
				return
			}
			active.log.ReceiptStatus = StatusAppliedConfirmed
			active.log.ReceiptLabel = LabelAppliedConfirmed
			active.log.ConfirmedAt = &now
			active.log.Detail = fmt.Sprintf("收到匹配 SeqID=%d 同号回执，确认已生效", frame.SeqID)
			active.markDone()
			snap := cloneLog(active.log)
			e.mu.Unlock()
			e.notifyUpdated(snap)
			return
		}
		if active.log.ReceiptStatus == StatusAppliedConfirmed {
			// Idempotent duplicate receipt for the current confirmed command!
			active.log.DuplicateReceipts++
			snap := cloneLog(active.log)
			e.mu.Unlock()
			e.notifyUpdated(snap)
			return
		}
	}

	// Check if this is an idempotent duplicate receipt for a previously confirmed command while NO newer command was issued,
	// vs a late/stale receipt that arrived AFTER timeout or AFTER a newer command was issued!
	if frame.SeqID > 0 {
		if oldCmd, exists := e.byDeviceSeq[deviceSeqKey(devAddr, frame.SeqID)]; exists {
			if oldCmd.log.ReceiptStatus == StatusAppliedConfirmed && (active == nil || active == oldCmd) {
				oldCmd.log.DuplicateReceipts++
				e.mu.Unlock()
				return
			}
		}
	}

	// Case 2: Late / stale / mismatched SeqID receipt! Discard without affecting any newer active command!
	e.staleReceiptCount++
	activeDesc := "none"
	if active != nil {
		activeDesc = fmt.Sprintf("SeqID=%d(%s)", active.log.SeqID, active.log.ReceiptStatus)
	}
	e.mu.Unlock()

	if e.cfg.OnAnomaly != nil {
		e.cfg.OnAnomaly(protocol.FrameAnomalyLog{
			OccurredAt: now,
			SourceAddr: devAddr,
			Transport:  "tcp",
			Reason:     protocol.AnomalyStaleSeqReceipt,
			RawHex:     frame.RawHex,
			Detail:     fmt.Sprintf("discarded stale/mismatched receipt SeqID=%d for terminal %s (current active: %s)", frame.SeqID, devAddr, activeDesc),
		})
	}
}

func (e *Engine) verify10NReadback(devAddr string, frame *protocol.DecodedFrame) {
	now := time.Now().UTC()
	e.mu.Lock()
	active := e.activeByDevice[devAddr]
	if active == nil || active.log.ProtocolVersion != protocol.Version10Plus4N || active.log.ReceiptStatus != StatusPending {
		e.mu.Unlock()
		return
	}

	matched := false
	checked := false
	var actualVal float64

	if active.hasExpected && active.targetField != "" {
		if v, ok := frame.Values[active.targetField]; ok {
			checked = true
			actualVal = v
			if math.Abs(v-active.expectedValue) <= 1e-3 {
				matched = true
			}
		}
	} else if active.hasExpected && len(frame.Fields) > 0 {
		for _, f := range frame.Fields {
			checked = true
			actualVal = f.Value
			if math.Abs(f.Value-active.expectedValue) <= 1e-3 {
				matched = true
				break
			}
		}
	}

	if matched {
		active.log.ReceiptStatus = StatusVerifiedReadback
		active.log.ReceiptLabel = LabelVerifiedReadback
		active.log.ConfirmedAt = &now
		active.log.Detail = fmt.Sprintf("10+4N 读回值 %.4g 与目标值 %.4g 一致，当前值已核对", actualVal, active.expectedValue)
		active.markDone()
		snap := cloneLog(active.log)
		e.mu.Unlock()
		e.notifyUpdated(snap)
		return
	}

	if checked && (active.failOnFirstMismatch10 || frame.IsReceipt) {
		active.log.ReceiptStatus = StatusUnknownOrTimeout
		active.log.ReceiptLabel = LabelUnknownOrTimeout
		active.log.Detail = fmt.Sprintf("10+4N 读回值 %.4g 与期望 %.4g 不一致，标记为本次执行未知/超时", actualVal, active.expectedValue)
		active.markDone()
		snap := cloneLog(active.log)
		e.mu.Unlock()
		e.notifyUpdated(snap)
		return
	}
	e.mu.Unlock()
}

func (e *Engine) onCommandTimeout(uid string) {
	e.mu.Lock()
	tc, ok := e.byUID[uid]
	if !ok || tc.log.ReceiptStatus != StatusPending {
		e.mu.Unlock()
		return
	}
	tc.log.ReceiptStatus = StatusUnknownOrTimeout
	tc.log.ReceiptLabel = LabelUnknownOrTimeout
	tc.log.Detail = "超过等待窗口未收到匹配回执/读回确认，标记为本次执行未知 / 超时"
	tc.markDone()
	snap := cloneLog(tc.log)
	e.mu.Unlock()

	e.notifyUpdated(snap)
}

func (e *Engine) runAutoRetries(uid string, maxRetries int, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for attempt := 0; attempt < maxRetries; attempt++ {
		e.mu.Lock()
		tc, ok := e.byUID[uid]
		if !ok {
			e.mu.Unlock()
			return
		}
		stopCh := tc.stopRetryCh
		e.mu.Unlock()

		select {
		case <-stopCh:
			return
		case <-ticker.C:
			e.mu.Lock()
			tc2, ok2 := e.byUID[uid]
			if !ok2 || tc2.log.ReceiptStatus != StatusPending {
				e.mu.Unlock()
				return
			}
			tc2.log.RetryCount++
			devAddr := tc2.log.DeviceAddr
			rawCopy := make([]byte, len(tc2.rawFrame))
			copy(rawCopy, tc2.rawFrame)
			snap := cloneLog(tc2.log)
			e.mu.Unlock()

			if len(rawCopy) > 0 && e.cfg.SendFrame != nil {
				_ = e.cfg.SendFrame(devAddr, rawCopy)
			}
			e.notifyUpdated(snap)
		}
	}
}

// GetCommand returns a copy of a CommandLog by commandUID.
func (e *Engine) GetCommand(uid string) CommandLog {
	e.mu.Lock()
	defer e.mu.Unlock()
	if tc, ok := e.byUID[uid]; ok {
		return cloneLog(tc.log)
	}
	return CommandLog{}
}

// ListLogs returns command logs newest-first, optionally filtered by deviceAddr and limit.
func (e *Engine) ListLogs(deviceAddr string, limit int) []CommandLog {
	filterDev := normalizeDeviceAddr(deviceAddr)
	if limit <= 0 {
		limit = 200
	}
	e.mu.Lock()
	defer e.mu.Unlock()

	out := make([]CommandLog, 0, minInt(limit, len(e.history)))
	for i := len(e.history) - 1; i >= 0 && len(out) < limit; i-- {
		uid := e.history[i]
		tc, ok := e.byUID[uid]
		if !ok {
			continue
		}
		if filterDev != "" && tc.log.DeviceAddr != filterDev {
			continue
		}
		out = append(out, cloneLog(tc.log))
	}
	return out
}

// StaleReceiptCount returns how many late/stale SeqID receipts have been discarded.
func (e *Engine) StaleReceiptCount() uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.staleReceiptCount
}

func (e *Engine) allocSeqLocked() uint16 {
	if e.nextSeq == 0 {
		e.nextSeq = 1
	}
	seq := e.nextSeq
	e.nextSeq++
	if e.nextSeq == 0 {
		e.nextSeq = 1
	}
	return seq
}

func (e *Engine) recordLocked(tc *trackedCommand) {
	e.byUID[tc.log.CommandUID] = tc
	e.history = append(e.history, tc.log.CommandUID)
	if len(e.history) > e.maxHistory {
		evictUID := e.history[0]
		e.history = e.history[1:]
		if old, ok := e.byUID[evictUID]; ok && old.log.ReceiptStatus != StatusPending {
			delete(e.byUID, evictUID)
			if old.log.SeqID > 0 {
				delete(e.byDeviceSeq, deviceSeqKey(old.log.DeviceAddr, old.log.SeqID))
			}
		}
	}
}

func (e *Engine) notifyUpdated(l CommandLog) {
	if e.cfg.OnCommandUpdated != nil {
		e.cfg.OnCommandUpdated(l)
	}
}

// TerminalSeqDeduplicator implements terminal-side idempotent deduplication for retried 14+4N SeqIDs:
// executing each unique non-zero SeqID at most once while echoing the cached receipt on duplicate retries.
type TerminalSeqDeduplicator struct {
	mu      sync.Mutex
	results map[uint16][]byte
	order   []uint16
	maxSize int
}

// NewTerminalSeqDeduplicator creates a terminal-side idempotency cache.
func NewTerminalSeqDeduplicator(maxSize int) *TerminalSeqDeduplicator {
	if maxSize <= 0 {
		maxSize = 128
	}
	return &TerminalSeqDeduplicator{
		results: make(map[uint16][]byte, maxSize),
		maxSize: maxSize,
	}
}

// ExecuteOnce runs handler only on the first arrival of seqID and returns (receiptBytes, wasDuplicate).
func (d *TerminalSeqDeduplicator) ExecuteOnce(seqID uint16, handler func() []byte) ([]byte, bool) {
	d.mu.Lock()
	if cached, exists := d.results[seqID]; exists && seqID != 0 {
		cp := make([]byte, len(cached))
		copy(cp, cached)
		d.mu.Unlock()
		return cp, true
	}
	d.mu.Unlock()

	res := handler()

	if seqID != 0 {
		d.mu.Lock()
		if cached, exists := d.results[seqID]; exists {
			cp := make([]byte, len(cached))
			copy(cp, cached)
			d.mu.Unlock()
			return cp, true
		}
		cp := make([]byte, len(res))
		copy(cp, res)
		d.results[seqID] = cp
		d.order = append(d.order, seqID)
		if len(d.order) > d.maxSize {
			evict := d.order[0]
			d.order = d.order[1:]
			delete(d.results, evict)
		}
		d.mu.Unlock()
	}
	return res, false
}

func normalizeDeviceAddr(s string) string {
	clean := strings.TrimSpace(s)
	if clean == "" {
		return ""
	}
	if u16, err := protocol.ParseDeviceAddrUint16(clean); err == nil && len(clean) <= 6 {
		return protocol.FormatDeviceAddr(u16)
	}
	return strings.ToUpper(clean)
}

func deviceSeqKey(dev string, seq uint16) string {
	return fmt.Sprintf("%s#%d", dev, seq)
}

func defaultCmdHex(cmdHex string, protoVer string) string {
	if strings.TrimSpace(cmdHex) != "" {
		if code, err := protocol.ParseUint16Hex(cmdHex); err == nil {
			return protocol.FormatCmdHex(code)
		}
		return strings.TrimSpace(cmdHex)
	}
	if protoVer == protocol.Version10Plus4N {
		return protocol.FormatCmdHex(protocol.CmdLegacyControl)
	}
	return protocol.FormatCmdHex(protocol.CmdControlDownlink)
}

func extractSlotsAndReadback(req SendCommandRequest) ([]float64, string, bool, float64) {
	targetField := strings.TrimSpace(req.TargetField)
	hasExp := req.ExpectedValue != nil
	var expVal float64
	if hasExp {
		expVal = *req.ExpectedValue
	}

	if len(req.SlotValues) > 0 {
		if !hasExp && len(req.SlotValues) >= 2 {
			hasExp = true
			expVal = req.SlotValues[1]
		} else if !hasExp && len(req.SlotValues) == 1 {
			hasExp = true
			expVal = req.SlotValues[0]
		}
		return req.SlotValues, targetField, hasExp, expVal
	}

	regCode := 1.0
	val := 1.0
	if req.Payload != nil {
		if tf, ok := req.Payload["targetField"].(string); ok && targetField == "" {
			targetField = tf
		}
		if tf, ok := req.Payload["field"].(string); ok && targetField == "" {
			targetField = tf
		}
		if rc, ok := numFromAny(req.Payload["registerCode"]); ok {
			regCode = rc
		} else if rc, ok := numFromAny(req.Payload["controlTarget"]); ok {
			regCode = rc
		}
		if v, ok := numFromAny(req.Payload["value"]); ok {
			val = v
			if !hasExp {
				hasExp = true
				expVal = v
			}
		} else if v, ok := numFromAny(req.Payload["targetValue"]); ok {
			val = v
			if !hasExp {
				hasExp = true
				expVal = v
			}
		} else if b, ok := req.Payload["pumpRunning"].(bool); ok {
			if b {
				val = 1
			} else {
				val = 0
			}
			if targetField == "" {
				targetField = "pump_running"
			}
			if !hasExp {
				hasExp = true
				expVal = val
			}
		}
	}
	return []float64{regCode, val}, targetField, hasExp, expVal
}

func buildPayloadMap(req SendCommandRequest) map[string]any {
	out := make(map[string]any)
	for k, v := range req.Payload {
		out[k] = v
	}
	if len(req.SlotValues) > 0 {
		out["slotValues"] = req.SlotValues
	}
	if req.TargetField != "" {
		out["targetField"] = req.TargetField
	}
	if req.ExpectedValue != nil {
		out["expectedValue"] = *req.ExpectedValue
	}
	return out
}

func numFromAny(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case bool:
		if n {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

func resolveWaitDuration(waitMs int) time.Duration {
	if waitMs < 0 {
		return 0
	}
	if waitMs == 0 {
		return 150 * time.Millisecond
	}
	if waitMs > 5000 {
		return 5 * time.Second
	}
	return time.Duration(waitMs) * time.Millisecond
}

func cloneLog(l CommandLog) CommandLog {
	cp := l
	if l.PayloadJSON != nil {
		cp.PayloadJSON = make(map[string]any, len(l.PayloadJSON))
		for k, v := range l.PayloadJSON {
			cp.PayloadJSON[k] = v
		}
	}
	if l.ConfirmedAt != nil {
		t := *l.ConfirmedAt
		cp.ConfirmedAt = &t
	}
	return cp
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
