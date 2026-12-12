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
		return xor16(data, binary.LittleEndian)
	case ChecksumCRC16Modbus, "":
		fallthrough
	default:
		return crc16Modbus(data)
	}
}

// Keep numeric checksum computation independent of the byte order on the wire.
// The portal and the simulator encode all 16-bit fields in the template order.
func EncodeChecksum(algo string, endianness string, crc uint16) [2]byte {
	var out [2]byte
	byteOrderFor(endianness).PutUint16(out[:], crc)
	return out
}

func DecodeChecksum(algo string, endianness string, wire []byte) uint16 {
	if len(wire) < 2 {
		return 0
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
