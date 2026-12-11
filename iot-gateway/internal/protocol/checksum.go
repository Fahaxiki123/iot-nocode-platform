package protocol

import (
	"encoding/binary"
	"strings"
)

// ComputeChecksum calculates the 16-bit checksum over data (Header .. end of Data).
func ComputeChecksum(algo string, endianness string, data []byte) uint16 {
	switch strings.ToUpper(strings.TrimSpace(algo)) {
	case ChecksumCRC16CCITT:
		return crc16CCITT(data)
	case ChecksumSUM16:
		return sum16(data)
	case ChecksumXOR16:
		return xor16(data, byteOrderFor(endianness))
	case ChecksumCRC16Modbus, "":
		fallthrough
	default:
		return crc16Modbus(data)
	}
}

// EncodeChecksum writes the 16-bit checksum into a 2-byte slice according to algorithm and template endianness.
// Per V1.2 spec: CRC16-MODBUS uses poly 0xA001, init 0xFFFF, little-endian on wire.
// Other algorithms (CRC16-CCITT, SUM16, XOR16) follow the template's configured endianness.
func EncodeChecksum(algo string, endianness string, crc uint16) [2]byte {
	var out [2]byte
	norm := strings.ToUpper(strings.TrimSpace(algo))
	if norm == "" || norm == ChecksumCRC16Modbus {
		binary.LittleEndian.PutUint16(out[:], crc)
		return out
	}
	byteOrderFor(endianness).PutUint16(out[:], crc)
	return out
}

// DecodeChecksum reads the 2-byte wire checksum using the matching endianness rule.
func DecodeChecksum(algo string, endianness string, wire []byte) uint16 {
	if len(wire) < 2 {
		return 0
	}
	norm := strings.ToUpper(strings.TrimSpace(algo))
	if norm == "" || norm == ChecksumCRC16Modbus {
		return binary.LittleEndian.Uint16(wire[:2])
	}
	return byteOrderFor(endianness).Uint16(wire[:2])
}

func byteOrderFor(endianness string) binary.ByteOrder {
	if strings.EqualFold(strings.TrimSpace(endianness), EndianBig) {
		return binary.BigEndian
	}
	return binary.LittleEndian
}

// crc16Modbus computes standard Modbus RTU CRC-16 (poly 0xA001 reflected, init 0xFFFF).
func crc16Modbus(data []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, b := range data {
		crc ^= uint16(b)
		for i := 0; i < 8; i++ {
			if (crc & 0x0001) != 0 {
				crc = (crc >> 1) ^ 0xA001
			} else {
				crc >>= 1
			}
		}
	}
	return crc
}

// crc16CCITT computes CRC-16/CCITT-FALSE (poly 0x1021, init 0xFFFF).
func crc16CCITT(data []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, b := range data {
		crc ^= uint16(b) << 8
		for i := 0; i < 8; i++ {
			if (crc & 0x8000) != 0 {
				crc = (crc << 1) ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

func sum16(data []byte) uint16 {
	var sum uint16
	for _, b := range data {
		sum += uint16(b)
	}
	return sum
}

func xor16(data []byte, order binary.ByteOrder) uint16 {
	var acc uint16
	i := 0
	for ; i+1 < len(data); i += 2 {
		acc ^= order.Uint16(data[i : i+2])
	}
	if i < len(data) {
		var tail [2]byte
		tail[0] = data[i]
		acc ^= order.Uint16(tail[:])
	}
	return acc
}
