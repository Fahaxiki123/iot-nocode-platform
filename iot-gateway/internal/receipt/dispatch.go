package receipt

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"strings"
	"sync"
	"time"

	"iot-gateway/internal/protocol"
)

// Decode with nullable wire slots. A missing switch and an explicit zero have
// distinct meanings. Preserve the typed Go API used by internal callers.
func (r *SendCommandRequest) UnmarshalJSON(data []byte) error {
	type request SendCommandRequest
	var decoded request
	wire := struct {
		*request
		SlotValues []*float64 `json:"slotValues"`
		Slots      []struct {
			Type  string   `json:"type"`
			Value *float64 `json:"value"`
		} `json:"slots"`
	}{request: &decoded}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	for i, v := range wire.SlotValues {
		if v == nil {
			return fmt.Errorf("slotValues[%d] must be an explicit number", i)
		}
		decoded.SlotValues = append(decoded.SlotValues, *v)
	}
	for i, v := range wire.Slots {
		if v.Value == nil {
			return fmt.Errorf("slots[%d].value must be an explicit number", i)
		}
		decoded.Slots = append(decoded.Slots, ControlSlotItem{Type: v.Type, Value: *v.Value})
	}
	*r = SendCommandRequest(decoded)
	return nil
}

func dispatchLock(locks *[128]sync.Mutex, key string) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	l := &locks[h.Sum32()%uint32(len(locks))]
	l.Lock()
	return l.Unlock
}

func validation(code, message string) error {
	return &ParamValidationError{Code: code, Message: message}
}

func staleTemplate() error {
	return validation("TEMPLATE_STALE", "设备绑定的协议模板不可用或已修改，请刷新并重新绑定后下发")
}

func (e *Engine) commandAllowed(account, addr string) error {
	if e.cfg.CanControl != nil && !e.cfg.CanControl(account, addr) {
		return validation("CONTROL_PERMISSION_FORBIDDEN", "当前操作员已无权控制该终端")
	}
	return nil
}

// Fingerprint only operation semantics, not the caller's HTTP wait time,
// display name or retry UI. Maps are deterministically ordered by encoding/json.
func commandFingerprint(req SendCommandRequest, account string) (string, error) {
	req.CommandUID = ""
	req.DeviceAddr = normalizeDeviceAddr(req.DeviceAddr)
	req.DeviceAddrSnake = ""
	req.ActionLabel = ""
	req.WaitForReceipt = nil
	req.WaitMs = 0
	req.Slots = nil // normalized to SlotValues before reaching here
	if c, err := protocol.ParseUint16Hex(req.CmdHex); err == nil {
		req.CmdHex = protocol.FormatCmdHex(c)
	}
	b, err := json.Marshal(struct {
		Account string
		Request SendCommandRequest
	}{account, req})
	if err != nil {
		return "", validation(ErrCodeInvalidCommandParams, "无效的指令参数")
	}
	return fmt.Sprintf("%x", sha256.Sum256(b)), nil
}

func restoreCommandMetadata(l *CommandLog) {
	if v, ok := l.PayloadJSON["_requestFingerprint"].(string); ok {
		l.RequestFingerprint = v
	}
	if v, ok := l.PayloadJSON["_templateId"].(string); ok {
		l.TemplateID = v
	}
	switch v := l.PayloadJSON["_templateRevision"].(type) {
	case int:
		l.TemplateRevision = v
	case float64:
		l.TemplateRevision = int(v)
	}
}

func replay(l CommandLog, fingerprint string, fromDisk bool) (CommandLog, error) {
	restoreCommandMetadata(&l)
	if l.RequestFingerprint == "" || fingerprint != l.RequestFingerprint {
		return CommandLog{}, validation("IDEMPOTENCY_KEY_CONFLICT", "该请求号已用于其他参数或操作，已阻止重复下发")
	}
	if fromDisk && l.ReceiptStatus == StatusPending {
		// There may have been a power loss just after writing to the terminal.
		// Do not infer success or allow this request to acquire a new session.
		l.ReceiptStatus = StatusSessionDisconnected
		l.ReceiptLabel = LabelSessionDisconnected
		l.Detail = "原会话已失效，本次执行结果未知，禁止重发"
	}
	l.IdempotentReplay = true
	if l.ReceiptStatus == StatusRejectedOffline {
		return l, &OfflineControlError{DeviceAddr: l.DeviceAddr, Code: ErrCodeOfflineBlindControl, Message: l.Detail, Log: l}
	}
	return l, nil
}

func persistenceError() error {
	return validation("COMMAND_PERSISTENCE_UNAVAILABLE", "指令无法可靠登记，已取消下发")
}

// reserve executes outside the state lock. The writer/UID locks prevent a
// second in-process sender from observing an unregistered command in between.
func (e *Engine) reserve(l *CommandLog, fingerprint string) (CommandLog, bool, error) {
	l.RequestFingerprint = fingerprint
	l.PayloadJSON["_requestFingerprint"] = fingerprint
	l.PayloadJSON["_templateId"] = l.TemplateID
	l.PayloadJSON["_templateRevision"] = l.TemplateRevision
	if e.cfg.ReserveCommand != nil {
		existing, err := e.cfg.ReserveCommand(cloneLog(*l))
		if err != nil {
			return CommandLog{}, false, persistenceError()
		}
		if existing != nil {
			prev, err := replay(*existing, fingerprint, true)
			return prev, false, err
		}
	}
	return CommandLog{}, true, nil
}

func (e *Engine) existingCommand(uid, fingerprint string) (CommandLog, bool, error) {
	if uid == "" {
		return CommandLog{}, false, nil
	}
	if log := e.GetCommand(uid); log.CommandUID != "" {
		prev, err := replay(log, fingerprint, false)
		return prev, true, err
	}
	if e.cfg.LookupCommand != nil {
		existing, err := e.cfg.LookupCommand(uid)
		if err != nil {
			return CommandLog{}, false, persistenceError()
		}
		if existing != nil {
			prev, err := replay(*existing, fingerprint, true)
			return prev, true, err
		}
	}
	return CommandLog{}, false, nil
}

func (e *Engine) validateRoute(l CommandLog) error {
	if err := e.commandAllowed(l.IssuedBy, l.DeviceAddr); err != nil {
		return err
	}
	info := e.cfg.LookupTerminal(l.DeviceAddr)
	if info.Unclaimed {
		return validation("TERMINAL_UNCLAIMED", "设备尚未认领")
	}
	if !info.Exists || !info.Online || l.SessionID == "" || l.SessionID != info.ActiveSessionID {
		return validation("CROSS_SESSION_RETRY_FORBIDDEN", "设备的通讯会话已经失效")
	}
	tpl, ok := e.cfg.Registry.GetStrict(l.TemplateID)
	if !ok || !tpl.IsActive || tpl.Revision != l.TemplateRevision || tpl.VersionType != l.ProtocolVersion ||
		info.TemplateID != l.TemplateID || info.ProtocolVersion != l.ProtocolVersion || info.SiteID != l.SiteID {
		return staleTemplate()
	}
	if _, _, err := selectControlCommand(tpl, l.CmdHex); err != nil {
		return staleTemplate()
	}
	return nil
}

// Caller holds the device writer. Manual and automatic retries share one
// gate and never regenerate wire data, reset the expiry, or switch sessions.
func (e *Engine) retry(uid, addr, session, operator string) (CommandLog, error) {
	e.mu.Lock()
	tc := e.byUID[uid]
	if tc == nil || tc.log.DeviceAddr != addr || tc.log.ProtocolVersion != protocol.Version14Plus4N || tc.log.SeqID == 0 || len(tc.rawFrame) == 0 {
		e.mu.Unlock()
		return CommandLog{}, validation("COMMAND_RETRY_FORBIDDEN", "找不到可在原会话重试的指令")
	}
	if session == "" || session != tc.sessionID || tc.log.ReceiptStatus == StatusSessionDisconnected {
		e.mu.Unlock()
		return CommandLog{}, validation("CROSS_SESSION_RETRY_FORBIDDEN", "禁止跨断线或重连重发指令")
	}
	log := cloneLog(tc.log)
	e.mu.Unlock()
	if err := e.commandAllowed(operator, addr); err != nil {
		return CommandLog{}, err
	}
	if err := e.validateRoute(log); err != nil {
		return CommandLog{}, err
	}
	e.mu.Lock()
	if e.activeByDevice[addr] != tc || tc.log.ReceiptStatus != StatusPending || !time.Now().Before(tc.expiresAt) {
		e.mu.Unlock()
		return CommandLog{}, validation("COMMAND_RETRY_FORBIDDEN", "该指令已结束、被替代或过期，不得重试")
	}
	tc.log.RetryCount++
	tc.log.StateVersion++
	log = cloneLog(tc.log)
	raw := append([]byte(nil), tc.rawFrame...)
	e.mu.Unlock()
	e.notifyUpdated(log)
	if err := e.validateRoute(log); err != nil {
		return CommandLog{}, err
	}
	if !e.maySend(tc) {
		return CommandLog{}, validation("COMMAND_RETRY_FORBIDDEN", "已终止等待，取消重试")
	}
	if e.cfg.SendFrameSession != nil {
		if err := e.cfg.SendFrameSession(addr, session, raw); err != nil {
			e.OnSessionBroken(addr, session)
			cur := e.GetCommand(uid)
			return cur, &TransportSendError{Code: ErrCodeTransportSendFailed, Message: err.Error(), Log: cur}
		}
	}
	return e.GetCommand(uid), nil
}

func (e *Engine) maySend(tc *trackedCommand) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return tc.log.ReceiptStatus == StatusPending && e.activeByDevice[tc.log.DeviceAddr] == tc && time.Now().Before(tc.expiresAt)
}

// ResendSameSeq is for internal retries; the HTTP entry point also checks the caller.
func (e *Engine) ResendSameSeq(uid, session string) (CommandLog, error) {
	l := e.GetCommand(uid)
	unlock := dispatchLock(&e.writers, l.DeviceAddr)
	defer unlock()
	return e.retry(uid, l.DeviceAddr, session, l.IssuedBy)
}

func (e *Engine) runAutoRetries(uid, session string, maxRetries int, interval time.Duration) {
	e.mu.Lock()
	tc := e.byUID[uid]
	e.mu.Unlock()
	if tc == nil {
		return
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for i := 0; i < maxRetries; i++ {
		select {
		case <-tc.stopRetryCh:
			return
		case <-tick.C:
			if _, err := e.ResendSameSeq(uid, session); err != nil {
				return
			}
		}
	}
}

func normalizeInputs(req *SendCommandRequest) error {
	req.CommandUID = strings.TrimSpace(req.CommandUID)
	if len(req.CommandUID) > 64 {
		return validation(ErrCodeInvalidCommandParams, "请求号长度不得超过 64 字节")
	}
	if len(req.Slots) > 0 {
		if len(req.SlotValues) > 0 && len(req.SlotValues) != len(req.Slots) {
			return validation(ErrCodeMissingRequiredSlots, "槽位数量不一致")
		}
		if len(req.SlotValues) == 0 {
			req.SlotValues = make([]float64, len(req.Slots))
			for i, item := range req.Slots {
				req.SlotValues[i] = item.Value
			}
		} else {
			for i, item := range req.Slots {
				if item.Value != req.SlotValues[i] {
					return validation(ErrCodeInvalidCommandParams, "控制槽位的参数不一致")
				}
			}
		}
	}
	return nil
}
