package storage

import (
	"fmt"
	"math"
	"strings"

	"iot-gateway/internal/protocol"
)

func protectedColumn(table, key string) bool {
	if table == "terminals" || protectedCoreColumns[key] {
		return true
	}
	if table == "telemetry_records" {
		switch key {
		case "temperature", "pressure", "flow_rate", "voltage", "pump_running", "alarm_code", "lon", "lat":
			return true
		}
	}
	return false
}

// Normalise before validating an inline binding. No column is created when
// the selected source and declared destination are incompatible.
func (m *Manager) validateBinding(fm FieldMapping, col NoCodeColumn) error {
	if fm.TemplateID == "" {
		fm.TemplateID = protocol.DefaultTemplate14ID
	}
	if fm.CmdHex == "" {
		if fm.TemplateID == protocol.DefaultTemplate10ID {
			fm.CmdHex = protocol.FormatCmdHex(protocol.CmdLegacyReport4)
		} else {
			fm.CmdHex = protocol.FormatCmdHex(protocol.CmdTelemetryReport14)
		}
	}
	tpl, ok := m.registry.GetStrict(fm.TemplateID)
	if !ok || !tpl.IsActive {
		return fmt.Errorf("%w: 未找到启用的协议模板 %s", ErrInvalidIdentifier, fm.TemplateID)
	}
	code, err := protocol.ParseUint16Hex(fm.CmdHex)
	if err != nil {
		return fmt.Errorf("%w: 无效命令码 %s", ErrInvalidIdentifier, fm.CmdHex)
	}
	cmd, ok := protocol.FindCommand(tpl, code)
	if !ok || cmd.IsControl || cmd.IsReceipt || cmd.Direction == "downlink" || cmd.Direction == "receipt" {
		return fmt.Errorf("%w: 请选择模板中有效的上报命令", ErrInvalidIdentifier)
	}
	for _, s := range cmd.Slots {
		if s.FieldKey != strings.TrimSpace(fm.FieldKey) {
			continue
		}
		kind := normalizeNoCodeDataType(col.DataType)
		switch kind {
		case "number", "text", "jsonb":
			return nil
		case "integer", "boolean":
			if (s.DataType == protocol.SlotTypeUint32 || s.DataType == protocol.SlotTypeInt32) && math.Trunc(s.Scale) == s.Scale && math.Trunc(s.Offset) == s.Offset {
				return nil
			}
		case "gps":
			if s.GpsRole == "lon" || s.GpsRole == "lat" {
				return nil
			}
		}
		return fmt.Errorf("%w: 协议测点 %s (%s) 不能直接绑定到 %s.%s (%s)", ErrInvalidIdentifier, s.FieldKey, s.DataType, col.TableName, col.ColKey, kind)
	}
	return fmt.Errorf("%w: 模板 %s 的命令 %s 没有测点 %s", ErrInvalidIdentifier, fm.TemplateID, fm.CmdHex, fm.FieldKey)
}

func (m *Manager) validateMapping(fm FieldMapping) error {
	if fm.TargetTable == "terminals" && (fm.TargetColumn == "lon" || fm.TargetColumn == "lat") {
		return m.validateBinding(fm, NoCodeColumn{TableName: fm.TargetTable, ColKey: fm.TargetColumn, DataType: "gps"})
	}
	tbl, ok := m.GetNoCodeTable(fm.TargetTable)
	if ok {
		for _, c := range tbl.Columns {
			if c.ColKey == fm.TargetColumn {
				return m.validateBinding(fm, c)
			}
		}
	}
	return fmt.Errorf("%w: 未登记的目标列 %s.%s", ErrInvalidIdentifier, fm.TargetTable, fm.TargetColumn)
}

// Dynamic column IDs survive physical SQL renames. Capture the IDs from the
// same snapshot as the mappings so queued data cannot land in a reused key.
func targetColumnIDs(tbl NoCodeTable, metrics map[string]any) map[string]int64 {
	var ids map[string]int64
	for _, col := range tbl.Columns {
		if col.ID <= 0 || protectedColumn(tbl.TableName, col.ColKey) {
			continue
		}
		if _, ok := metrics[col.ColKey]; !ok {
			continue
		}
		if ids == nil {
			ids = make(map[string]int64)
		}
		ids[col.ColKey] = col.ID
	}
	return ids
}

func (m *Manager) resolveQueuedColumns(table string, row *TelemetryRow) error {
	if len(row.ColumnIDs) == 0 {
		return nil
	}
	tbl, ok := m.GetNoCodeTable(table)
	if !ok {
		return &PGError{Code: "22023", Message: "Missing business table: " + table}
	}
	keys := make(map[int64]string, len(tbl.Columns))
	for _, col := range tbl.Columns {
		keys[col.ID] = col.ColKey
	}
	var remapped map[string]any
	for oldKey, id := range row.ColumnIDs {
		key, ok := keys[id]
		if !ok || key == "" {
			return &PGError{Code: "22023", Message: fmt.Sprintf("Missing physical column %s.%s (id %d)", table, oldKey, id)}
		}
		if key == oldKey {
			continue
		}
		if remapped == nil {
			remapped = make(map[string]any, len(row.Metrics))
			for k, v := range row.Metrics {
				if _, dynamic := row.ColumnIDs[k]; !dynamic {
					remapped[k] = v
				}
			}
		}
	}
	if remapped != nil {
		for k, id := range row.ColumnIDs {
			remapped[keys[id]] = row.Metrics[k]
		}
		row.Metrics = remapped
	}
	return nil
}
