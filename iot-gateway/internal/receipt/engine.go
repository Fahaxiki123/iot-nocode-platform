package receipt

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"iot-gateway/internal/protocol"
)

const (
	ErrCodeOfflineBlindControl   = "TERMINAL_OFFLINE_BLIND_CONTROL_FORBIDDEN"
	ErrCodeCapabilityUnsupported = "CAPABILITY_UNSUPPORTED"
	ErrCodeInvalidCommandParams  = "INVALID_COMMAND_PARAMS"
	ErrCodeNoControlCommands     = "NO_CONTROL_COMMANDS_DECLARED"
	ErrCodeCommandNotDeclared    = "COMMAND_NOT_DECLARED"
	ErrCodeMissingRequiredSlots  = "MISSING_REQUIRED_SLOTS"
	ErrCodeParamOutOfRange       = "PARAM_OUT_OF_RANGE"
	ErrCodeTransportSendFailed   = "TRANSPORT_SEND_FAILED"

	StatusRejectedOffline     = "rejected_offline"
	StatusPending             = "pending"
	StatusAppliedConfirmed    = "applied_confirmed"
	StatusVerifiedReadback    = "verified_readback"
	StatusUnknownOrTimeout    = "unknown_or_timeout"
	StatusExecFailed          = "exec_failed"
	StatusInvalidReceipt      = "invalid_receipt"
	StatusReadbackMismatch    = "readback_mismatch"
	StatusSessionDisconnected = "session_disconnected"

	LabelRejectedOffline     = "设备离线 · 禁止盲控"
	LabelPending14N          = "等待同号回执"
	LabelPending10N          = "等待读回核对"
	LabelAppliedConfirmed    = "已生效"
	LabelVerifiedReadback    = "当前值已核对（无请求号·仅核对最新上报值）"
	LabelUnknownOrTimeout    = "本次执行未知 / 超时"
	LabelExecFailed          = "设备执行失败"
	LabelInvalidReceipt      = "回执格式异常"
	LabelReadbackMismatch    = "回读值不符"
	LabelSessionDisconnected = "连接断开或重连 · 已终止重试"

	DefaultPressureTolerance = 0.02
	MaxAutoRetries           = 5
	MinRetryIntervalMs       = 200
	MaxRetryIntervalMs       = 30000
)

// IsTerminalStatus reports whether a command receipt status is terminal and must never regress to pending.
func IsTerminalStatus(status string) bool {
	switch status {
	case StatusRejectedOffline,
		StatusAppliedConfirmed,
		StatusVerifiedReadback,
		StatusUnknownOrTimeout,
		StatusExecFailed,
		StatusInvalidReceipt,
		StatusReadbackMismatch,
		StatusSessionDisconnected:
		return true
	default:
		return false
	}
}

// OfflineControlError is returned (HTTP 409) when attempting to control an offline or session-less terminal.
type OfflineControlError struct {
	DeviceAddr string     `json:"deviceAddr"`
	Code       string     `json:"code"`
	Message    string     `json:"message"`
	Log        CommandLog `json:"commandLog"`
}

func (e *OfflineControlError) Error() string {
	return fmt.Sprintf("%s: %s (%s)", e.Code, e.Message, e.DeviceAddr)
}

// CapabilityError is returned (HTTP 400) when a control request invokes an action unsupported by the terminal's template (e.g. set_pressure on 10+4N).
type CapabilityError struct {
	DeviceAddr string `json:"deviceAddr"`
	Capability string `json:"capability"`
	Code       string `json:"code"`
	Message    string `json:"message"`
}

func (e *CapabilityError) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// ParamValidationError is returned (HTTP 400) when control parameters are missing, NaN/Inf, or out of bounds.
type ParamValidationError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *ParamValidationError) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// TransportSendError is returned (HTTP 502) when writing the command frame to the active socket fails.
type TransportSendError struct {
	Code    string     `json:"code"`
	Message string     `json:"message"`
	Log     CommandLog `json:"commandLog"`
}

func (e *TransportSendError) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// CommandLog mirrors the PostgreSQL command_logs audit table and JSON API response.
type CommandLog struct {
	ID                int64          `json:"id"`
	CommandUID        string         `json:"commandUid"`
	DeviceAddr        string         `json:"deviceAddr"`
	SiteID            int64          `json:"siteId,omitempty"`
	SessionID         string         `json:"sessionId,omitempty"`
	ProtocolVersion   string         `json:"protocolVersion"`
	TemplateID        string         `json:"templateId,omitempty"`
	CmdHex            string         `json:"cmdHex"`
	SeqID             uint16         `json:"seqId"`
	ActionLabel       string         `json:"actionLabel"`
	PayloadJSON       map[string]any `json:"payloadJson"`
	RawHex            string         `json:"rawHex"`
	ReceiptStatus     string         `json:"receiptStatus"`
	ReceiptLabel      string         `json:"receiptLabel"`
	StateVersion      uint64         `json:"stateVersion,omitempty"`
	RetryCount        int            `json:"retryCount"`
	DuplicateReceipts int            `json:"duplicateReceipts,omitempty"`
	IssuedBy          string         `json:"issuedBy"`
	IssuedAt          time.Time      `json:"issuedAt"`
	ConfirmedAt       *time.Time     `json:"confirmedAt,omitempty"`
	Detail            string         `json:"detail,omitempty"`
}

// ControlSlotItem supports [{ "type": "uint32", "value": 1 }] JSON slot payloads from Web Portal / simulator.
type ControlSlotItem struct {
	Type  string  `json:"type,omitempty"`
	Value float64 `json:"value"`
}

// SendCommandRequest specifies a control/parameter-set command from the Web UI or REST API.
type SendCommandRequest struct {
	CommandUID            string            `json:"commandUid,omitempty"`
	RetryOfCommandUID     string            `json:"retryOfCommandUid,omitempty"`
	RetryCommandUID       string            `json:"retryCommandUid,omitempty"`
	DeviceAddr            string            `json:"deviceAddr"`
	DeviceAddrSnake       string            `json:"device_addr,omitempty"`
	ProtocolVersion       string            `json:"protocolVersion,omitempty"`
	TemplateID            string            `json:"templateId,omitempty"`
	CmdHex                string            `json:"cmdHex,omitempty"`
	Action                string            `json:"action,omitempty"` // "start_pump" | "stop_pump" | "set_pressure" | "pump_switch"
	ActionLabel           string            `json:"actionLabel,omitempty"`
	PumpSwitch            *int              `json:"pumpSwitch,omitempty"`
	TargetPressure        *float64          `json:"targetPressure,omitempty"`
	SlotValues            []float64         `json:"slotValues,omitempty"`
	Slots                 []ControlSlotItem `json:"slots,omitempty"`
	Params                map[string]any    `json:"params,omitempty"`
	Payload               map[string]any    `json:"payload,omitempty"`
	TargetField           string            `json:"targetField,omitempty"`
	ExpectedValue         *float64          `json:"expectedValue,omitempty"`
	FailOnFirstMismatch10 bool              `json:"failOnFirstMismatch10,omitempty"`
	SimulateTimeout       bool              `json:"simulateTimeout,omitempty"`
	TimeoutMs             int               `json:"timeoutMs,omitempty"`
	AutoRetries           int               `json:"autoRetries,omitempty"`
	RetryIntervalMs       int               `json:"retryIntervalMs,omitempty"`
	WaitMs                int               `json:"waitMs,omitempty"`
	WaitForReceipt        *bool             `json:"waitForReceipt,omitempty"`
	IssuedBy              string            `json:"-"` // ALWAYS populated by server session, NEVER decoded from client JSON!
}

type setpointExpectation struct {
	FieldKey     string
	Unit         string
	TargetValue  float64
	Tolerance    float64
	AckSlotIndex int
	IsSwitch     bool
}

type trackedCommand struct {
	log                   CommandLog
	sessionID             string
	pairedAckCmd          uint16
	rawFrame              []byte
	targetField           string
	expectedSetpoints     []setpointExpectation
	readbackChecks        []setpointExpectation
	failOnFirstMismatch10 bool
	expiresAt             time.Time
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

// TerminalInfo supplies server-authoritative online status, live transport sessionID, site binding, and protocol binding.
type TerminalInfo struct {
	Exists          bool
	Online          bool
	ActiveSessionID string
	SiteID          int64
	ProtocolVersion string
	TemplateID      string
}

// Config wires dependencies into the V2.0 command receipt state machine.
type Config struct {
	Registry         *protocol.Registry
	DefaultTimeout   time.Duration
	LookupTerminal   func(deviceAddr string) TerminalInfo
	SendFrameSession func(deviceAddr string, sessionID string, raw []byte) error
	OnCommandUpdated func(log CommandLog)
	OnAnomaly        func(anomaly protocol.FrameAnomalyLog)
}

// Engine manages per-device SeqID allocation, session-isolated retries, strict paired-ACK & setpoint tolerance validation,
// 10+4N post-issuance readback verification, capability enforcement, and offline anti-blind-control.
type Engine struct {
	cfg Config

	mu                sync.Mutex
	nextID            int64
	nextSeqByDevice   map[string]uint16
	byUID             map[string]*trackedCommand
	byDeviceSeq       map[string]*trackedCommand // key: "0101#42"
	activeByDevice    map[string]*trackedCommand // key: "0101" -> latest pending command
	history           []string                   // ordered commandUIDs (newest last, capped)
	maxHistory        int
	staleReceiptCount uint64
}

// NewEngine creates a V2.0 command receipt state machine.
func NewEngine(cfg Config) *Engine {
	if cfg.Registry == nil {
		cfg.Registry = protocol.NewDefaultRegistry()
	}
	if cfg.DefaultTimeout <= 0 {
		cfg.DefaultTimeout = 5 * time.Second
	}
	return &Engine{
		cfg:             cfg,
		nextID:          1,
		nextSeqByDevice: make(map[string]uint16),
		byUID:           make(map[string]*trackedCommand),
		byDeviceSeq:     make(map[string]*trackedCommand),
		activeByDevice:  make(map[string]*trackedCommand),
		maxHistory:      1000,
	}
}

// SeedLogs restores persisted command audit logs (queried newest-first or oldest-first) and calibrates per-device SeqIDs.
func (e *Engine) SeedLogs(logs []CommandLog) {
	e.mu.Lock()
	defer e.mu.Unlock()
	// Sort/insert chronologically if logs arrived DESC so history has newest last
	ordered := make([]CommandLog, len(logs))
	copy(ordered, logs)
	if len(ordered) >= 2 && ordered[0].ID > ordered[len(ordered)-1].ID {
		for i, j := 0, len(ordered)-1; i < j; i, j = i+1, j-1 {
			ordered[i], ordered[j] = ordered[j], ordered[i]
		}
	}
	for _, l := range ordered {
		dev := normalizeDeviceAddr(l.DeviceAddr)
		l.DeviceAddr = dev
		if l.ID >= e.nextID {
			e.nextID = l.ID + 1
		}
		if dev != "" && l.SeqID > 0 {
			next := l.SeqID + 1
			if next == 0 {
				next = 1
			}
			if cur, ok := e.nextSeqByDevice[dev]; !ok || int16(next-cur) > 0 {
				e.nextSeqByDevice[dev] = next
			}
		}
		if l.CommandUID == "" {
			l.CommandUID = fmt.Sprintf("cmd-seed-%d", l.ID)
		}
		if _, exists := e.byUID[l.CommandUID]; exists {
			continue
		}
		// Any pre-restart "pending" command cannot be resumed across gateway restart (#5)
		if l.ReceiptStatus == StatusPending {
			l.ReceiptStatus = StatusSessionDisconnected
			l.ReceiptLabel = LabelSessionDisconnected
			l.Detail = "网关重启，原连接会话已失效，禁止跨重启重发"
		}
		tc := &trackedCommand{
			log:    l,
			doneCh: make(chan struct{}),
		}
		close(tc.doneCh)
		e.recordLocked(tc)
	}
}

// OnSessionBroken immediately terminates pending commands and auto-retries bound to brokenSessionID (#5).
func (e *Engine) OnSessionBroken(deviceAddr string, brokenSessionID string) {
	dev := normalizeDeviceAddr(deviceAddr)
	if dev == "" || brokenSessionID == "" {
		return
	}
	var updated *CommandLog
	e.mu.Lock()
	active := e.activeByDevice[dev]
	if active != nil && active.sessionID == brokenSessionID && active.log.ReceiptStatus == StatusPending {
		active.log.ReceiptStatus = StatusSessionDisconnected
		active.log.ReceiptLabel = LabelSessionDisconnected
		active.log.StateVersion++
		active.log.Detail = fmt.Sprintf("终端会话 %s 已断开或重连更换端口，已自动终止跨会话重试", brokenSessionID)
		active.markDone()
		cp := cloneLog(active.log)
		updated = &cp
	}
	e.mu.Unlock()

	if updated != nil {
		e.notifyUpdated(*updated)
	}
}

// IssueCommand validates terminal live session, enforces template capabilities and strict parameters,
// encodes and transmits the command frame on the bound session, and awaits rigorous V2.0 receipt/readback.
func (e *Engine) IssueCommand(req SendCommandRequest, operatorAccount string) (CommandLog, error) {
	rawDev := req.DeviceAddr
	if strings.TrimSpace(rawDev) == "" {
		rawDev = req.DeviceAddrSnake
	}
	devAddr := normalizeDeviceAddr(rawDev)
	if devAddr == "" {
		return CommandLog{}, &ParamValidationError{Code: "MISSING_DEVICE_ADDR", Message: "必须明确指定目标设备编号 deviceAddr"}
	}
	if len(req.SlotValues) == 0 && len(req.Slots) > 0 {
		req.SlotValues = make([]float64, len(req.Slots))
		for i, item := range req.Slots {
			req.SlotValues[i] = item.Value
		}
	}
	issuedBy := strings.TrimSpace(operatorAccount)
	if issuedBy == "" {
		return CommandLog{}, &ParamValidationError{Code: "UNAUTHENTICATED_OPERATOR", Message: "缺少服务端认证操作者身份"}
	}
	actionLabel := strings.TrimSpace(req.ActionLabel)
	if actionLabel == "" {
		actionLabel = "远程控制下发"
	}

	if e.cfg.LookupTerminal == nil {
		return CommandLog{}, &ParamValidationError{Code: ErrCodeInvalidCommandParams, Message: "终端状态查询未就绪"}
	}
	tInfo := e.cfg.LookupTerminal(devAddr)

	// Strictly use server-bound protocolVersion and templateId (forbid client override!)
	protoVer := tInfo.ProtocolVersion
	if protoVer != protocol.Version10Plus4N {
		protoVer = protocol.Version14Plus4N
	}
	tplID := tInfo.TemplateID
	if tplID == "" {
		if protoVer == protocol.Version10Plus4N {
			tplID = protocol.DefaultTemplate10ID
		} else {
			tplID = protocol.DefaultTemplate14ID
		}
	}
	if tInfo.Exists {
		if reqPV := strings.TrimSpace(req.ProtocolVersion); reqPV != "" && !strings.EqualFold(reqPV, protoVer) {
			return CommandLog{}, &ParamValidationError{
				Code:    "PROTOCOL_OVERRIDE_FORBIDDEN",
				Message: fmt.Sprintf("禁止覆盖终端已绑定协议版本 (%s)", protoVer),
			}
		}
		if reqTID := strings.TrimSpace(req.TemplateID); reqTID != "" && !strings.EqualFold(reqTID, tplID) {
			return CommandLog{}, &ParamValidationError{
				Code:    "PROTOCOL_OVERRIDE_FORBIDDEN",
				Message: fmt.Sprintf("禁止覆盖终端已绑定协议模板 (%s)", tplID),
			}
		}
	}

	// 1. MANDATORY ANTI-BLIND-CONTROL GUARD: must exist, be online, AND hold an active live transport session!
	if !tInfo.Exists || !tInfo.Online || strings.TrimSpace(tInfo.ActiveSessionID) == "" {
		now := time.Now().UTC()
		reasonMsg := "终端当前离线或无活跃通讯连接，禁止盲控下发指令"
		if !tInfo.Exists {
			reasonMsg = "目标终端不存在或未注册，禁止盲控下发指令"
		} else if tInfo.Online && strings.TrimSpace(tInfo.ActiveSessionID) == "" {
			reasonMsg = "终端无实时活跃 TCP/UDP 会话连接，禁止仅凭缓存状态盲控下发"
		}
		e.mu.Lock()
		id := e.nextID
		e.nextID++
		uid := strings.TrimSpace(req.CommandUID)
		if uid == "" {
			uid = fmt.Sprintf("cmd-%d-%d", now.UnixMilli(), id)
		}
		rejLog := CommandLog{
			ID:              id,
			CommandUID:      uid,
			DeviceAddr:      devAddr,
			SiteID:          tInfo.SiteID,
			ProtocolVersion: protoVer,
			TemplateID:      tplID,
			CmdHex:          defaultControlCmdHex(protoVer),
			SeqID:           0,
			ActionLabel:     actionLabel,
			PayloadJSON:     buildPayloadMap(req),
			RawHex:          "",
			ReceiptStatus:   StatusRejectedOffline,
			ReceiptLabel:    LabelRejectedOffline,
			StateVersion:    1,
			RetryCount:      0,
			IssuedBy:        issuedBy,
			IssuedAt:        now,
			Detail:          reasonMsg,
		}
		tc := &trackedCommand{log: rejLog, doneCh: make(chan struct{})}
		close(tc.doneCh)
		e.recordLocked(tc)
		e.mu.Unlock()

		e.notifyUpdated(rejLog)
		return rejLog, &OfflineControlError{
			DeviceAddr: devAddr,
			Code:       ErrCodeOfflineBlindControl,
			Message:    reasonMsg,
			Log:        rejLog,
		}
	}

	activeSessionID := strings.TrimSpace(tInfo.ActiveSessionID)

	// 2. Check explicit same-SeqID manual retry — STRICTLY restricted to the EXACT SAME transport session!
	retryTargetUID := strings.TrimSpace(req.RetryOfCommandUID)
	if retryTargetUID == "" {
		retryTargetUID = strings.TrimSpace(req.RetryCommandUID)
	}
	if retryTargetUID != "" {
		e.mu.Lock()
		existing, ok := e.byUID[retryTargetUID]
		if !ok || existing.log.DeviceAddr != devAddr || existing.log.ProtocolVersion != protocol.Version14Plus4N || existing.log.SeqID == 0 {
			e.mu.Unlock()
			return CommandLog{}, &ParamValidationError{Code: ErrCodeInvalidCommandParams, Message: "未找到可同号重试的原 14+4N 指令"}
		}
		if existing.sessionID != activeSessionID || existing.log.ReceiptStatus == StatusSessionDisconnected {
			e.mu.Unlock()
			return CommandLog{}, &ParamValidationError{
				Code:    "CROSS_SESSION_RETRY_FORBIDDEN",
				Message: "终端已重连或更换会话，严禁跨断线/重连自动或手动重发旧序号指令",
			}
		}
		existing.log.RetryCount++
		existing.log.StateVersion++
		rawCopy := make([]byte, len(existing.rawFrame))
		copy(rawCopy, existing.rawFrame)
		sessID := existing.sessionID
		logSnapshot := cloneLog(existing.log)
		doneCh := existing.doneCh
		isPending := existing.log.ReceiptStatus == StatusPending
		e.mu.Unlock()

		// Notify retry state BEFORE transmitting so fast receipts strictly follow and never regress.
		e.notifyUpdated(logSnapshot)

		if e.cfg.SendFrameSession != nil {
			if sendErr := e.cfg.SendFrameSession(devAddr, sessID, rawCopy); sendErr != nil {
				e.OnSessionBroken(devAddr, sessID)
				return e.GetCommand(retryTargetUID), &TransportSendError{
					Code:    ErrCodeTransportSendFailed,
					Message: fmt.Sprintf("同会话重试发送失败: %v", sendErr),
					Log:     e.GetCommand(retryTargetUID),
				}
			}
		}

		if isPending {
			if waitDur := resolveWaitDuration(req.WaitMs); waitDur > 0 {
				select {
				case <-doneCh:
				case <-time.After(waitDur):
				}
			}
		}
		return e.GetCommand(retryTargetUID), nil
	}

	// 3. Resolve bound ProtocolTemplate and validate downlink CommandDef & Capabilities (#7)
	tpl, ok := e.cfg.Registry.GetStrict(tplID)
	if !ok {
		tpl, ok = e.cfg.Registry.Get(protoVer)
	}
	if !ok || tpl.VersionType != protoVer {
		return CommandLog{}, &ParamValidationError{Code: ErrCodeInvalidCommandParams, Message: fmt.Sprintf("终端绑定协议模板 %s 不可用", tplID)}
	}

	cmdDef, cmdCode, err := selectControlCommand(tpl, req.CmdHex)
	if err != nil {
		return CommandLog{}, err
	}

	pairedAckCmd := cmdCode | 0x8000
	if cmdDef.PairedCmdHex != "" {
		if pc, pErr := protocol.ParseUint16Hex(cmdDef.PairedCmdHex); pErr == nil {
			pairedAckCmd = pc
		}
	}
	pairedAckDef, _ := protocol.FindCommand(tpl, pairedAckCmd)

	slots, parsedSpec, err := validateAndBuildControlSlots(req, *cmdDef, pairedAckDef, devAddr)
	if err != nil {
		return CommandLog{}, err
	}

	addrUint16, err := protocol.ParseDeviceAddrUint16(devAddr)
	if err != nil {
		return CommandLog{}, &ParamValidationError{Code: ErrCodeInvalidCommandParams, Message: err.Error()}
	}

	timeoutDur := e.cfg.DefaultTimeout
	if req.TimeoutMs > 0 {
		if req.TimeoutMs < 20 {
			timeoutDur = 20 * time.Millisecond
		} else if req.TimeoutMs > 60000 {
			timeoutDur = 60 * time.Second
		} else {
			timeoutDur = time.Duration(req.TimeoutMs) * time.Millisecond
		}
	}

	e.mu.Lock()
	id := e.nextID
	e.nextID++

	var seqID uint16
	pendingLabel := LabelPending10N
	if protoVer == protocol.Version14Plus4N {
		seqID = e.allocDeviceSeqLocked(devAddr)
		pendingLabel = LabelPending14N
	}

	rawBytes, encErr := protocol.EncodeFrame(tpl, addrUint16, cmdCode, seqID, slots)
	if encErr != nil {
		e.mu.Unlock()
		return CommandLog{}, &ParamValidationError{Code: ErrCodeInvalidCommandParams, Message: encErr.Error()}
	}

	now := time.Now().UTC()
	uid := strings.TrimSpace(req.CommandUID)
	if uid == "" || e.byUID[uid] != nil {
		uid = fmt.Sprintf("cmd-%d-%d", now.UnixMilli(), id)
	}

	// Supersede any older pending command on this device cleanly
	var superseded *CommandLog
	if prev, hasPrev := e.activeByDevice[devAddr]; hasPrev && prev.log.ReceiptStatus == StatusPending {
		prev.log.ReceiptStatus = StatusUnknownOrTimeout
		prev.log.ReceiptLabel = LabelUnknownOrTimeout
		prev.log.StateVersion++
		prev.log.Detail = fmt.Sprintf("已被新指令 %s (SeqID=%d) 替代，旧指令结果置为未知/超时", uid, seqID)
		prev.markDone()
		cp := cloneLog(prev.log)
		superseded = &cp
	}

	cmdLog := CommandLog{
		ID:              id,
		CommandUID:      uid,
		DeviceAddr:      devAddr,
		SiteID:          tInfo.SiteID,
		SessionID:       activeSessionID,
		ProtocolVersion: protoVer,
		TemplateID:      tpl.ID,
		CmdHex:          protocol.FormatCmdHex(cmdCode),
		SeqID:           seqID,
		ActionLabel:     actionLabel,
		PayloadJSON:     buildPayloadMap(req),
		RawHex:          protocol.FormatHexSpaced(rawBytes),
		ReceiptStatus:   StatusPending,
		ReceiptLabel:    pendingLabel,
		StateVersion:    1,
		RetryCount:      0,
		IssuedBy:        issuedBy,
		IssuedAt:        now,
	}

	tc := &trackedCommand{
		log:                   cmdLog,
		sessionID:             activeSessionID,
		pairedAckCmd:          pairedAckCmd,
		rawFrame:              rawBytes,
		targetField:           parsedSpec.targetField,
		expectedSetpoints:     parsedSpec.expectedSetpoints,
		readbackChecks:        parsedSpec.readbackChecks,
		failOnFirstMismatch10: req.FailOnFirstMismatch10,
		expiresAt:             now.Add(timeoutDur),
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
	pendingSnap := cloneLog(tc.log)
	e.mu.Unlock()

	if superseded != nil {
		e.notifyUpdated(*superseded)
	}

	// Publish initial "pending" state BEFORE transmitting on the wire so ultra-fast / synchronous
	// receipts can NEVER be overwritten by a stale post-send pending notification (#4).
	e.notifyUpdated(pendingSnap)

	if req.SimulateTimeout {
		e.onCommandTimeout(uid)
		return e.GetCommand(uid), nil
	}

	// 4. Transmit over bound session; NEVER swallow transport write failures as HTTP 200!
	if e.cfg.SendFrameSession != nil {
		if sendErr := e.cfg.SendFrameSession(devAddr, activeSessionID, rawBytes); sendErr != nil {
			var failedSnap *CommandLog
			e.mu.Lock()
			if tc.log.ReceiptStatus == StatusPending {
				tc.log.ReceiptStatus = StatusSessionDisconnected
				tc.log.ReceiptLabel = LabelSessionDisconnected
				tc.log.StateVersion++
				tc.log.Detail = fmt.Sprintf("指令下发链路写入失败: %v", sendErr)
				tc.markDone()
				cp := cloneLog(tc.log)
				failedSnap = &cp
			}
			curSnap := cloneLog(tc.log)
			e.mu.Unlock()

			if failedSnap != nil {
				e.notifyUpdated(*failedSnap)
			}
			return curSnap, &TransportSendError{
				Code:    ErrCodeTransportSendFailed,
				Message: fmt.Sprintf("指令写入终端会话失败: %v", sendErr),
				Log:     curSnap,
			}
		}
	}

	// 5. Optional clamped same-session automatic retry loop for 14+4N
	autoRetries := clampInt(req.AutoRetries, 0, MaxAutoRetries)
	if protoVer == protocol.Version14Plus4N && autoRetries > 0 {
		intervalMs := req.RetryIntervalMs
		if intervalMs <= 0 {
			intervalMs = 400
		}
		intervalMs = clampInt(intervalMs, MinRetryIntervalMs, MaxRetryIntervalMs)
		go e.runAutoRetries(uid, activeSessionID, autoRetries, time.Duration(intervalMs)*time.Millisecond)
	}

	if waitDur := resolveWaitDuration(req.WaitMs); waitDur > 0 {
		select {
		case <-tc.doneCh:
		case <-time.After(waitDur):
		}
	}

	return e.GetCommand(uid), nil
}

// ResendSameSeq explicitly re-transmits an existing pending 14+4N command on its EXACT original sessionID.
func (e *Engine) ResendSameSeq(commandUID string, currentSessionID string) (CommandLog, error) {
	e.mu.Lock()
	tc, ok := e.byUID[commandUID]
	if !ok {
		e.mu.Unlock()
		return CommandLog{}, &ParamValidationError{Code: ErrCodeInvalidCommandParams, Message: fmt.Sprintf("unknown commandUid %q", commandUID)}
	}
	if currentSessionID != "" && tc.sessionID != "" && tc.sessionID != currentSessionID {
		e.mu.Unlock()
		return CommandLog{}, &ParamValidationError{
			Code:    "CROSS_SESSION_RETRY_FORBIDDEN",
			Message: "终端会话已变更，禁止跨连接重发",
		}
	}
	if tc.log.ReceiptStatus == StatusSessionDisconnected {
		e.mu.Unlock()
		return CommandLog{}, &ParamValidationError{
			Code:    "SESSION_DISCONNECTED",
			Message: "原会话已断开，禁止重发",
		}
	}
	tc.log.RetryCount++
	tc.log.StateVersion++
	devAddr := tc.log.DeviceAddr
	sessID := tc.sessionID
	rawCopy := make([]byte, len(tc.rawFrame))
	copy(rawCopy, tc.rawFrame)
	snap := cloneLog(tc.log)
	e.mu.Unlock()

	e.notifyUpdated(snap)

	if len(rawCopy) > 0 && e.cfg.SendFrameSession != nil {
		if err := e.cfg.SendFrameSession(devAddr, sessID, rawCopy); err != nil {
			e.OnSessionBroken(devAddr, sessID)
			return e.GetCommand(commandUID), &TransportSendError{
				Code:    ErrCodeTransportSendFailed,
				Message: err.Error(),
				Log:     e.GetCommand(commandUID),
			}
		}
	}
	return e.GetCommand(commandUID), nil
}

// OnIncomingFrame processes uplink 14+4N paired ACK frames and 10+4N post-issuance readback frames.
// Returns true ONLY if the frame was a dedicated receipt/ACK frame (e.g. 0x8101).
func (e *Engine) OnIncomingFrame(frame *protocol.DecodedFrame, incomingSessionID string) bool {
	if frame == nil {
		return false
	}
	devAddr := normalizeDeviceAddr(frame.DeviceAddr)

	if frame.VersionType == protocol.Version10Plus4N {
		e.verify10NReadback(devAddr, frame, incomingSessionID)
		return frame.IsReceipt
	}

	// 14+4N: STRICTLY accept only dedicated receipt/ACK commands (NEVER treat echoed downlink or telemetry as ACK!).
	if !frame.IsReceipt {
		return false
	}

	e.handle14NReceipt(devAddr, frame, incomingSessionID)
	return true
}

func (e *Engine) handle14NReceipt(devAddr string, frame *protocol.DecodedFrame, incomingSessionID string) {
	now := frame.ReceivedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}

	e.mu.Lock()
	active := e.activeByDevice[devAddr]

	sessionMatches := active != nil && (active.sessionID == "" || incomingSessionID == "" || active.sessionID == incomingSessionID)
	cmdMatches := active != nil && frame.CmdCode == active.pairedAckCmd
	seqMatches := active != nil && frame.SeqID > 0 && active.log.ProtocolVersion == protocol.Version14Plus4N && active.log.SeqID == frame.SeqID

	if active != nil && seqMatches && sessionMatches && cmdMatches {
		if active.log.ReceiptStatus == StatusPending {
			if now.After(active.expiresAt) {
				active.log.ReceiptStatus = StatusUnknownOrTimeout
				active.log.ReceiptLabel = LabelUnknownOrTimeout
				active.log.StateVersion++
				active.log.Detail = "回执到达已超过指令有效期窗口"
				active.markDone()
				e.staleReceiptCount++
				snap := cloneLog(active.log)
				e.mu.Unlock()
				e.notifyUpdated(snap)
				e.emitStaleAnomaly(now, devAddr, frame, "receipt arrived after command expiry")
				return
			}

			// 1) Require explicit exec_code (or exec_result_code) slot; 0-slot or missing -> invalid_receipt!
			execCode, hasExec := lookupExecCode(frame.Values)
			if !hasExec || frame.SlotCount < 1 {
				active.log.ReceiptStatus = StatusInvalidReceipt
				active.log.ReceiptLabel = LabelInvalidReceipt
				active.log.StateVersion++
				active.log.Detail = "回执缺少结果状态码槽位 (exec_code)，拒绝判定为已生效"
				active.markDone()
				snap := cloneLog(active.log)
				e.mu.Unlock()
				e.notifyUpdated(snap)
				return
			}

			// 2) V2.0 Golden Spec: exec_code == 1 means success; 0 = refused/unexecuted; >=2 = hardware fault!
			codeInt := int(math.Round(execCode))
			if codeInt != 1 {
				active.log.ReceiptStatus = StatusExecFailed
				active.log.ReceiptLabel = LabelExecFailed
				active.log.StateVersion++
				active.log.Detail = fmt.Sprintf("终端返回执行未成功状态码 exec_code=%d (仅 1 代表执行成功)", codeInt)
				active.markDone()
				snap := cloneLog(active.log)
				e.mu.Unlock()
				e.notifyUpdated(snap)
				return
			}

			// 3) Generic template-driven setpoint readback tolerance verification (target_pressure, target_temp, etc.)
			appliedSummaries := make([]string, 0, len(active.expectedSetpoints))
			for _, sp := range active.expectedSetpoints {
				appliedVal, hasApplied := lookupAppliedSetpoint(frame, sp)
				if !hasApplied || frame.SlotCount < sp.AckSlotIndex+1 {
					active.log.ReceiptStatus = StatusInvalidReceipt
					active.log.ReceiptLabel = LabelInvalidReceipt
					active.log.StateVersion++
					active.log.Detail = fmt.Sprintf("回执缺少 %s 对应的实际生效回读槽位", sp.FieldKey)
					active.markDone()
					snap := cloneLog(active.log)
					e.mu.Unlock()
					e.notifyUpdated(snap)
					return
				}
				tol := sp.Tolerance
				if tol <= 0 {
					tol = DefaultPressureTolerance
				}
				diff := math.Abs(appliedVal - sp.TargetValue)
				if diff > tol+1e-9 {
					unitSuffix := ""
					if sp.Unit != "" {
						unitSuffix = " " + sp.Unit
					}
					active.log.ReceiptStatus = StatusReadbackMismatch
					active.log.ReceiptLabel = LabelReadbackMismatch
					active.log.StateVersion++
					active.log.Detail = fmt.Sprintf("设定值回读不符 (%s): 目标 %.3f%s，实际回读 %.3f%s (偏差 %.3f > 容差 ±%.3f%s)",
						sp.FieldKey, sp.TargetValue, unitSuffix, appliedVal, unitSuffix, diff, tol, unitSuffix)
					active.markDone()
					snap := cloneLog(active.log)
					e.mu.Unlock()
					e.notifyUpdated(snap)
					return
				}
				unitSuffix := ""
				if sp.Unit != "" {
					unitSuffix = sp.Unit
				}
				appliedSummaries = append(appliedSummaries, fmt.Sprintf("%s=%.3f%s", sp.FieldKey, appliedVal, unitSuffix))
			}

			// All V2.0/V2.0.1 causal & tolerance checks passed!
			active.log.ReceiptStatus = StatusAppliedConfirmed
			active.log.ReceiptLabel = LabelAppliedConfirmed
			active.log.StateVersion++
			active.log.ConfirmedAt = &now
			if len(appliedSummaries) > 0 {
				active.log.Detail = fmt.Sprintf("同会话同号回执确认已生效 (SeqID=%d, exec_code=1, 回读: %s)", frame.SeqID, strings.Join(appliedSummaries, ", "))
			} else {
				active.log.Detail = fmt.Sprintf("同会话同号回执确认已生效 (SeqID=%d, exec_code=1)", frame.SeqID)
			}
			active.markDone()
			snap := cloneLog(active.log)
			e.mu.Unlock()
			e.notifyUpdated(snap)
			return
		}

		// Idempotent duplicate ACK on the same session for an already finalized command
		if active.log.ReceiptStatus == StatusAppliedConfirmed {
			active.log.DuplicateReceipts++
			active.log.StateVersion++
			snap := cloneLog(active.log)
			e.mu.Unlock()
			e.notifyUpdated(snap)
			return
		}
	}

	// Stale / mismatched SeqID / cross-session / wrong paired Cmd receipt -> discard & log!
	e.staleReceiptCount++
	activeDesc := "none"
	if active != nil {
		activeDesc = fmt.Sprintf("SeqID=%d(status=%s,sess=%s,expectCmd=0x%04X)",
			active.log.SeqID, active.log.ReceiptStatus, active.sessionID, active.pairedAckCmd)
	}
	e.mu.Unlock()

	e.emitStaleAnomaly(now, devAddr, frame,
		fmt.Sprintf("discarded stale/unmatched receipt SeqID=%d Cmd=%s sess=%s for terminal %s (active: %s)",
			frame.SeqID, frame.CmdHex, incomingSessionID, devAddr, activeDesc))
}

func (e *Engine) verify10NReadback(devAddr string, frame *protocol.DecodedFrame, incomingSessionID string) {
	now := frame.ReceivedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}

	e.mu.Lock()
	active := e.activeByDevice[devAddr]
	if active == nil || active.log.ProtocolVersion != protocol.Version10Plus4N || active.log.ReceiptStatus != StatusPending {
		e.mu.Unlock()
		return
	}

	// Must be on the same session AND strictly after command IssuedAt (never match pre-command cached telemetry!)
	if active.sessionID != "" && incomingSessionID != "" && active.sessionID != incomingSessionID {
		e.mu.Unlock()
		return
	}
	if !now.After(active.log.IssuedAt) {
		e.mu.Unlock()
		return
	}

	if len(active.readbackChecks) == 0 {
		e.mu.Unlock()
		return
	}

	allMatched := true
	matchedParts := make([]string, 0, len(active.readbackChecks))
	mismatchDetail := ""

	for _, sp := range active.readbackChecks {
		actualVal, ok := lookupReadbackValue(frame.Values, sp, active.targetField, len(active.readbackChecks) == 1)
		if !ok {
			e.mu.Unlock()
			return
		}
		tol := sp.Tolerance
		if sp.IsSwitch {
			tol = 1e-3
		} else if tol <= 0 {
			tol = DefaultPressureTolerance
		}
		if math.Abs(actualVal-sp.TargetValue) > tol+1e-9 {
			allMatched = false
			mismatchDetail = fmt.Sprintf("%s 实际 %.3f != 目标 %.3f", sp.FieldKey, actualVal, sp.TargetValue)
			break
		}
		matchedParts = append(matchedParts, fmt.Sprintf("%s=%.3g", sp.FieldKey, actualVal))
	}

	if allMatched {
		active.log.ReceiptStatus = StatusVerifiedReadback
		active.log.ReceiptLabel = LabelVerifiedReadback
		active.log.StateVersion++
		active.log.ConfirmedAt = &now
		active.log.Detail = fmt.Sprintf("10+4N 最新上报回读值 (%s) 与指令目标值吻合（无请求号·仅核对最新上报值）", strings.Join(matchedParts, ", "))
		active.markDone()
		snap := cloneLog(active.log)
		e.mu.Unlock()
		e.notifyUpdated(snap)
		return
	}

	if active.failOnFirstMismatch10 {
		active.log.ReceiptStatus = StatusUnknownOrTimeout
		active.log.ReceiptLabel = LabelUnknownOrTimeout
		active.log.StateVersion++
		active.log.Detail = fmt.Sprintf("10+4N 最新上报回读值不符 (%s)，标记为本次执行未知 / 超时", mismatchDetail)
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
	tc.log.StateVersion++
	tc.log.Detail = "超过等待期限未收到匹配回执/回读核对，标记为本次执行未知 / 超时"
	tc.markDone()
	snap := cloneLog(tc.log)
	e.mu.Unlock()

	e.notifyUpdated(snap)
}

func (e *Engine) runAutoRetries(uid string, boundSessionID string, maxRetries int, interval time.Duration) {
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
			if !ok2 || tc2.log.ReceiptStatus != StatusPending || tc2.sessionID != boundSessionID {
				e.mu.Unlock()
				return
			}
			// Verify terminal is still on the exact same live session before auto-retrying
			if e.cfg.LookupTerminal != nil {
				curInfo := e.cfg.LookupTerminal(tc2.log.DeviceAddr)
				if !curInfo.Online || curInfo.ActiveSessionID != boundSessionID {
					tc2.log.ReceiptStatus = StatusSessionDisconnected
					tc2.log.ReceiptLabel = LabelSessionDisconnected
					tc2.log.StateVersion++
					tc2.log.Detail = "自动重试前检测到会话已断开或重连，已终止重试"
					tc2.markDone()
					aborted := cloneLog(tc2.log)
					e.mu.Unlock()
					e.notifyUpdated(aborted)
					return
				}
			}
			tc2.log.RetryCount++
			tc2.log.StateVersion++
			devAddr := tc2.log.DeviceAddr
			rawCopy := make([]byte, len(tc2.rawFrame))
			copy(rawCopy, tc2.rawFrame)
			snap := cloneLog(tc2.log)
			e.mu.Unlock()

			e.notifyUpdated(snap)

			if len(rawCopy) > 0 && e.cfg.SendFrameSession != nil {
				if err := e.cfg.SendFrameSession(devAddr, boundSessionID, rawCopy); err != nil {
					e.OnSessionBroken(devAddr, boundSessionID)
					return
				}
			}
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

func (e *Engine) allocDeviceSeqLocked(devAddr string) uint16 {
	seq := e.nextSeqByDevice[devAddr]
	if seq == 0 {
		seq = 1
	}
	next := seq + 1
	if next == 0 {
		next = 1
	}
	e.nextSeqByDevice[devAddr] = next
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

func (e *Engine) emitStaleAnomaly(now time.Time, devAddr string, frame *protocol.DecodedFrame, detail string) {
	if e.cfg.OnAnomaly != nil {
		e.cfg.OnAnomaly(protocol.FrameAnomalyLog{
			OccurredAt: now,
			SourceAddr: devAddr,
			Transport:  "tcp",
			Reason:     protocol.AnomalyStaleSeqReceipt,
			RawHex:     frame.RawHex,
			Detail:     detail,
		})
	}
}

// TerminalSeqDeduplicator implements terminal-side idempotent deduplication for retried 14+4N SeqIDs within one session.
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

type controlSlotSpec struct {
	targetField       string
	expectedSetpoints []setpointExpectation
	readbackChecks    []setpointExpectation
}

func isDownlinkCommand(c protocol.CommandDef) bool {
	return c.IsControl || strings.EqualFold(c.Direction, "downlink") || strings.EqualFold(c.Direction, "down")
}

func selectControlCommand(tpl protocol.ProtocolTemplate, requestedCmdHex string) (*protocol.CommandDef, uint16, error) {
	var downlinks []*protocol.CommandDef
	for i := range tpl.Commands {
		if isDownlinkCommand(tpl.Commands[i]) {
			downlinks = append(downlinks, &tpl.Commands[i])
		}
	}
	if len(downlinks) == 0 {
		return nil, 0, &ParamValidationError{
			Code:    ErrCodeNoControlCommands,
			Message: fmt.Sprintf("终端绑定模板 %s 为只读协议，未声明任何下行控制命令", tpl.ID),
		}
	}
	if strings.TrimSpace(requestedCmdHex) != "" {
		code, err := protocol.ParseUint16Hex(requestedCmdHex)
		if err != nil {
			return nil, 0, &ParamValidationError{Code: ErrCodeInvalidCommandParams, Message: fmt.Sprintf("非法命令码 %q", requestedCmdHex)}
		}
		cmdDef, ok := protocol.FindCommand(tpl, code)
		if !ok || !isDownlinkCommand(*cmdDef) {
			return nil, 0, &ParamValidationError{
				Code:    ErrCodeCommandNotDeclared,
				Message: fmt.Sprintf("终端绑定模板 %s 未声明下行控制命令 0x%04X", tpl.ID, code),
			}
		}
		return cmdDef, code, nil
	}
	code, err := protocol.ParseUint16Hex(downlinks[0].CmdHex)
	if err != nil {
		return nil, 0, &ParamValidationError{Code: ErrCodeInvalidCommandParams, Message: fmt.Sprintf("模板 %s 下行控制命令码格式无效: %v", tpl.ID, err)}
	}
	return downlinks[0], code, nil
}

func validateAndBuildControlSlots(req SendCommandRequest, cmdDef protocol.CommandDef, pairedAckDef *protocol.CommandDef, devAddr string) ([]float64, controlSlotSpec, error) {
	spec := controlSlotSpec{
		targetField: strings.TrimSpace(req.TargetField),
	}

	// Preserve strict CapabilityError (400 CAPABILITY_UNSUPPORTED) when caller explicitly invokes
	// set_pressure / targetPressure on a command lacking set_pressure capability (e.g. legacy 10+4N 0x0102).
	_, hasNestedPressure := lookupNestedNum(req.Params, req.Payload, "targetPressure", "target_pressure", "target_pressure_setpoint", "pressureSetpoint")
	hasPressureInput := req.TargetPressure != nil || hasNestedPressure
	wantsSetPressure := strings.EqualFold(req.Action, "set_pressure") || hasPressureInput
	if len(req.SlotValues) >= 2 && cmdDef.ExpectedSlots < 2 && cmdDef.HasCapability(protocol.CapabilityPumpSwitch) && !cmdDef.HasCapability(protocol.CapabilitySetPressure) {
		wantsSetPressure = true
	}
	if wantsSetPressure && !cmdDef.HasCapability(protocol.CapabilitySetPressure) {
		return nil, spec, &CapabilityError{
			DeviceAddr: devAddr,
			Capability: protocol.CapabilitySetPressure,
			Code:       ErrCodeCapabilityUnsupported,
			Message:    fmt.Sprintf("终端 %s 当前绑定模板仅支持 %v，不支持远程设压 (set_pressure)", devAddr, cmdDef.Capabilities),
		}
	}

	expectedN := len(cmdDef.Slots)
	if expectedN == 0 {
		expectedN = cmdDef.ExpectedSlots
	}

	var values []float64
	if len(req.SlotValues) > 0 {
		if expectedN > 0 && len(req.SlotValues) != expectedN {
			return nil, spec, &ParamValidationError{
				Code:    ErrCodeMissingRequiredSlots,
				Message: fmt.Sprintf("控制命令 %s 声明了 %d 个必填参数槽位，实际收到 %d 个，严禁隐式补齐或裁剪槽位", cmdDef.CmdHex, expectedN, len(req.SlotValues)),
			}
		}
		values = make([]float64, len(req.SlotValues))
		copy(values, req.SlotValues)
	} else if expectedN == 0 {
		values = []float64{}
	} else {
		values = make([]float64, expectedN)
		var missing []string
		for i := 0; i < expectedN; i++ {
			var slot protocol.SlotDef
			if i < len(cmdDef.Slots) {
				slot = cmdDef.Slots[i]
			}
			val, ok := resolveExplicitSlotValue(req, slot, expectedN)
			if !ok {
				keyName := slot.FieldKey
				if keyName == "" {
					keyName = fmt.Sprintf("slot_%d", i)
				}
				missing = append(missing, keyName)
				continue
			}
			values[i] = val
		}
		if len(missing) > 0 {
			return nil, spec, &ParamValidationError{
				Code:    ErrCodeMissingRequiredSlots,
				Message: fmt.Sprintf("控制命令 %s 缺少必填槽位参数: %s（严禁隐式补齐或覆盖其他槽位）", cmdDef.CmdHex, strings.Join(missing, ", ")),
			}
		}
	}

	// Validate every slot value strictly against declared type, switch enum, and min..max bounds.
	ackSlotCursor := 1 // paired ACK slot 0 is always exec_code
	for i, v := range values {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, spec, &ParamValidationError{
				Code:    ErrCodeParamOutOfRange,
				Message: fmt.Sprintf("槽位 %d 参数非法 (NaN/Inf)", i),
			}
		}
		var slot protocol.SlotDef
		if i < len(cmdDef.Slots) {
			slot = cmdDef.Slots[i]
		}
		keyName := slot.FieldKey
		if keyName == "" {
			keyName = fmt.Sprintf("slot_%d", i)
		}
		isSwitch := isSwitchSlot(slot)
		if isSwitch && v != 0 && v != 1 {
			return nil, spec, &ParamValidationError{
				Code:    ErrCodeParamOutOfRange,
				Message: fmt.Sprintf("开关槽位 %s 仅允许 0 或 1，收到 %v", keyName, v),
			}
		}
		if strings.EqualFold(slot.DataType, protocol.SlotTypeUint32) && v < 0 {
			return nil, spec, &ParamValidationError{
				Code:    ErrCodeParamOutOfRange,
				Message: fmt.Sprintf("无符号整型槽位 %s 不允许负值 %v", keyName, v),
			}
		}
		if slot.Min != nil && v < *slot.Min-1e-9 {
			return nil, spec, &ParamValidationError{
				Code:    ErrCodeParamOutOfRange,
				Message: fmt.Sprintf("槽位 %s 设定值 %v 超出允许下限 %v%s", keyName, v, *slot.Min, slot.Unit),
			}
		}
		if slot.Max != nil && v > *slot.Max+1e-9 {
			return nil, spec, &ParamValidationError{
				Code:    ErrCodeParamOutOfRange,
				Message: fmt.Sprintf("槽位 %s 设定值 %v 超出允许上限 %v%s", keyName, v, *slot.Max, slot.Unit),
			}
		}
		if keyName == "target_pressure" && slot.Min == nil && slot.Max == nil && (v < 0 || v > 10.0) {
			return nil, spec, &ParamValidationError{
				Code:    ErrCodeParamOutOfRange,
				Message: "目标压力设定值超出安全允许范围 (0 ~ 10.0 MPa)",
			}
		}

		// Record 10+4N readback check for every slot
		rbTarget := v
		if req.ExpectedValue != nil && expectedN == 1 {
			rbTarget = *req.ExpectedValue
		}
		spec.readbackChecks = append(spec.readbackChecks, setpointExpectation{
			FieldKey:    keyName,
			Unit:        slot.Unit,
			TargetValue: rbTarget,
			Tolerance:   slot.Tolerance,
			IsSwitch:    isSwitch,
		})

		// Record 14+4N paired-ACK setpoint tolerance expectation for numeric setpoint slots
		tol := slot.Tolerance
		hasMatchingAckSlot := false
		ackIdx := ackSlotCursor
		if pairedAckDef != nil {
			if idx, ackTol, found := findPairedAckSlot(pairedAckDef, keyName); found {
				hasMatchingAckSlot = true
				ackIdx = idx
				if tol <= 0 && ackTol > 0 {
					tol = ackTol
				}
			}
		}
		if !isSwitch && (tol > 0 || hasMatchingAckSlot || keyName == "target_pressure") {
			if tol <= 0 {
				tol = DefaultPressureTolerance
			}
			spec.expectedSetpoints = append(spec.expectedSetpoints, setpointExpectation{
				FieldKey:     keyName,
				Unit:         slot.Unit,
				TargetValue:  v,
				Tolerance:    tol,
				AckSlotIndex: ackIdx,
				IsSwitch:     false,
			})
			ackSlotCursor++
		}
	}

	if spec.targetField == "" && len(spec.readbackChecks) == 1 && spec.readbackChecks[0].FieldKey == "pump_switch" {
		spec.targetField = "pump_running"
	}

	return values, spec, nil
}

func isSwitchSlot(slot protocol.SlotDef) bool {
	if strings.EqualFold(slot.ControlKind, "switch") || strings.EqualFold(slot.ControlWidget, "switch") {
		return true
	}
	return slot.FieldKey == "pump_switch"
}

func resolveExplicitSlotValue(req SendCommandRequest, slot protocol.SlotDef, expectedN int) (float64, bool) {
	key := strings.TrimSpace(slot.FieldKey)
	if key != "" {
		camel := snakeToCamel(key)
		if v, ok := lookupNestedNum(req.Params, req.Payload, key, camel); ok {
			return v, true
		}
	}
	if key == "pump_switch" {
		if req.PumpSwitch != nil {
			return float64(*req.PumpSwitch), true
		}
		if v, ok := lookupNestedNum(req.Params, req.Payload, "pumpSwitch", "pump_switch", "pump_running", "pumpRunning"); ok {
			return v, true
		}
		if strings.EqualFold(req.Action, "start_pump") {
			return 1, true
		}
		if strings.EqualFold(req.Action, "stop_pump") {
			return 0, true
		}
	}
	if key == "target_pressure" {
		if req.TargetPressure != nil {
			return *req.TargetPressure, true
		}
		if v, ok := lookupNestedNum(req.Params, req.Payload, "targetPressure", "target_pressure", "target_pressure_setpoint", "pressureSetpoint"); ok {
			return v, true
		}
	}
	if expectedN == 1 && req.ExpectedValue != nil {
		return *req.ExpectedValue, true
	}
	return 0, false
}

func findPairedAckSlot(ackDef *protocol.CommandDef, fieldKey string) (int, float64, bool) {
	if ackDef == nil {
		return 0, 0, false
	}
	candidates := appliedKeyCandidates(fieldKey)
	for i, s := range ackDef.Slots {
		for _, c := range candidates {
			if strings.EqualFold(s.FieldKey, c) {
				return i, s.Tolerance, true
			}
		}
	}
	return 0, 0, false
}

func appliedKeyCandidates(fieldKey string) []string {
	key := strings.ToLower(strings.TrimSpace(fieldKey))
	var out []string
	if strings.HasPrefix(key, "target_") {
		suffix := strings.TrimPrefix(key, "target_")
		out = append(out, "applied_"+suffix, "actual_"+suffix)
		if suffix == "temp" {
			out = append(out, "applied_temperature", "actual_temperature")
		} else if suffix == "temperature" {
			out = append(out, "applied_temp", "actual_temp")
		}
	}
	out = append(out, "applied_"+key, "actual_"+key, "applied_value")
	return out
}

func lookupExecCode(vals map[string]float64) (float64, bool) {
	if v, ok := vals["exec_code"]; ok {
		return v, true
	}
	if v, ok := vals["exec_result_code"]; ok {
		return v, true
	}
	return 0, false
}

func lookupAppliedSetpoint(frame *protocol.DecodedFrame, sp setpointExpectation) (float64, bool) {
	for _, key := range appliedKeyCandidates(sp.FieldKey) {
		if v, ok := frame.Values[key]; ok {
			return v, true
		}
	}
	if sp.AckSlotIndex > 0 && sp.AckSlotIndex < len(frame.Fields) {
		f := frame.Fields[sp.AckSlotIndex]
		if f.Key != "exec_code" && f.Key != "exec_result_code" {
			return f.Value, true
		}
	}
	return 0, false
}

func lookupReadbackValue(vals map[string]float64, sp setpointExpectation, customField string, isSingle bool) (float64, bool) {
	if isSingle && customField != "" {
		if v, ok := vals[customField]; ok {
			return v, true
		}
	}
	key := strings.ToLower(strings.TrimSpace(sp.FieldKey))
	var candidates []string
	if key == "pump_switch" {
		candidates = append(candidates, "pump_running", "pump_switch", "pump_state")
	} else if strings.HasPrefix(key, "target_") {
		suffix := strings.TrimPrefix(key, "target_")
		candidates = append(candidates, suffix, key, "actual_"+suffix)
		if suffix == "temp" {
			candidates = append(candidates, "temperature")
		} else if suffix == "temperature" {
			candidates = append(candidates, "temp")
		}
	} else {
		candidates = append(candidates, key)
	}
	for _, c := range candidates {
		if v, ok := vals[c]; ok {
			return v, true
		}
	}
	return 0, false
}

func snakeToCamel(s string) string {
	parts := strings.Split(strings.TrimSpace(s), "_")
	if len(parts) <= 1 {
		return s
	}
	var b strings.Builder
	b.WriteString(parts[0])
	for _, p := range parts[1:] {
		if p == "" {
			continue
		}
		b.WriteString(strings.ToUpper(p[:1]))
		if len(p) > 1 {
			b.WriteString(p[1:])
		}
	}
	return b.String()
}

func lookupNestedNum(m1, m2 map[string]any, keys ...string) (float64, bool) {
	for _, m := range []map[string]any{m1, m2} {
		if m == nil {
			continue
		}
		for _, k := range keys {
			if raw, exists := m[k]; exists && raw != nil {
				if v, ok := numFromAny(raw); ok {
					return v, true
				}
			}
		}
	}
	return 0, false
}

func normalizeDeviceAddr(s string) string {
	return protocol.NormalizeDeviceAddr(s)
}

func deviceSeqKey(dev string, seq uint16) string {
	return fmt.Sprintf("%s#%d", dev, seq)
}

func defaultControlCmdHex(protoVer string) string {
	if protoVer == protocol.Version10Plus4N {
		return protocol.FormatCmdHex(protocol.CmdLegacyControl1)
	}
	return protocol.FormatCmdHex(protocol.CmdControlDownlink14)
}

func buildPayloadMap(req SendCommandRequest) map[string]any {
	out := make(map[string]any)
	for k, v := range req.Params {
		out[k] = v
	}
	for k, v := range req.Payload {
		out[k] = v
	}
	if req.Action != "" {
		out["action"] = req.Action
	}
	if req.PumpSwitch != nil {
		out["pumpSwitch"] = *req.PumpSwitch
	}
	if req.TargetPressure != nil {
		out["targetPressure"] = *req.TargetPressure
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
	case string:
		if p, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil {
			return p, true
		}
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

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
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
