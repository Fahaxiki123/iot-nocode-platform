package api

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

const (
	wsOpContinuation    = 0x0
	wsOpText            = 0x1
	wsOpBinary          = 0x2
	wsOpClose           = 0x8
	wsOpPing            = 0x9
	wsOpPong            = 0xA
	maxWSClientMsgBytes = 1 << 20 // 1 MB single/fragmented client message cap against memory DoS (#32)
)

// WSConn is a zero-dependency RFC 6455 server WebSocket connection built on net/http.Hijacker.
type WSConn struct {
	conn    net.Conn
	rw      *bufio.ReadWriter
	writeMu sync.Mutex
	closed  bool
}

// UpgradeWebSocket performs an RFC 6455 HTTP/1.1 101 WebSocket handshake.
func UpgradeWebSocket(w http.ResponseWriter, r *http.Request) (*WSConn, error) {
	if !headerContainsToken(r.Header.Get("Connection"), "upgrade") ||
		!strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		http.Error(w, "websocket upgrade required", http.StatusUpgradeRequired)
		return nil, errors.New("missing websocket upgrade headers")
	}
	wsKey := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if wsKey == "" {
		http.Error(w, "missing Sec-WebSocket-Key", http.StatusBadRequest)
		return nil, errors.New("missing Sec-WebSocket-Key")
	}

	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijacking not supported", http.StatusInternalServerError)
		return nil, errors.New("http.Hijacker not supported")
	}
	netConn, rw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}

	acceptSum := sha1.Sum([]byte(wsKey + wsGUID))
	acceptKey := base64.StdEncoding.EncodeToString(acceptSum[:])

	resp := fmt.Sprintf(
		"HTTP/1.1 101 Switching Protocols\r\n"+
			"Upgrade: websocket\r\n"+
			"Connection: Upgrade\r\n"+
			"Sec-WebSocket-Accept: %s\r\n\r\n",
		acceptKey,
	)
	_ = netConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := rw.WriteString(resp); err != nil {
		_ = netConn.Close()
		return nil, err
	}
	if err := rw.Flush(); err != nil {
		_ = netConn.Close()
		return nil, err
	}
	_ = netConn.SetWriteDeadline(time.Time{})

	return &WSConn{
		conn: netConn,
		rw:   rw,
	}, nil
}

// WriteJSON serializes v to JSON and writes it as a single RFC 6455 unmasked server Text frame.
func (c *WSConn) WriteJSON(v any) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.WriteFrame(wsOpText, payload)
}

// WriteFrame writes an unmasked server-to-client WebSocket frame supporting 7-bit, 16-bit, and 64-bit lengths.
func (c *WSConn) WriteFrame(opcode byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed {
		return net.ErrClosed
	}

	_ = c.conn.SetWriteDeadline(time.Now().Add(8 * time.Second))
	var hdr [10]byte
	hdr[0] = 0x80 | (opcode & 0x0F) // FIN=1
	hdrLen := 2
	n := len(payload)
	switch {
	case n < 126:
		hdr[1] = byte(n)
	case n <= 65535:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hdrLen = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hdrLen = 10
	}

	if _, err := c.rw.Write(hdr[:hdrLen]); err != nil {
		c.closed = true
		_ = c.conn.Close()
		return err
	}
	if n > 0 {
		if _, err := c.rw.Write(payload); err != nil {
			c.closed = true
			_ = c.conn.Close()
			return err
		}
	}
	if err := c.rw.Flush(); err != nil {
		c.closed = true
		_ = c.conn.Close()
		return err
	}
	return nil
}

// ReadMessage reads the next complete client message, handling Ping/Pong/Close control frames automatically.
func (c *WSConn) ReadMessage() (byte, []byte, error) {
	var msgBuf []byte
	var msgOpcode byte

	for {
		_ = c.conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		var h [2]byte
		if _, err := io.ReadFull(c.rw, h[:]); err != nil {
			return 0, nil, err
		}
		fin := (h[0] & 0x80) != 0
		opcode := h[0] & 0x0F
		masked := (h[1] & 0x80) != 0
		payloadLen := uint64(h[1] & 0x7F)

		if payloadLen == 126 {
			var ext [2]byte
			if _, err := io.ReadFull(c.rw, ext[:]); err != nil {
				return 0, nil, err
			}
			payloadLen = uint64(binary.BigEndian.Uint16(ext[:]))
		} else if payloadLen == 127 {
			var ext [8]byte
			if _, err := io.ReadFull(c.rw, ext[:]); err != nil {
				return 0, nil, err
			}
			payloadLen = binary.BigEndian.Uint64(ext[:])
		}
		if payloadLen > maxWSClientMsgBytes || uint64(len(msgBuf))+payloadLen > maxWSClientMsgBytes {
			_ = c.Close()
			return 0, nil, errors.New("websocket client message exceeds 1MB limit")
		}

		var maskKey [4]byte
		if masked {
			if _, err := io.ReadFull(c.rw, maskKey[:]); err != nil {
				return 0, nil, err
			}
		}

		payload := make([]byte, int(payloadLen))
		if payloadLen > 0 {
			if _, err := io.ReadFull(c.rw, payload); err != nil {
				return 0, nil, err
			}
			if masked {
				for i := range payload {
					payload[i] ^= maskKey[i&3]
				}
			}
		}

		switch opcode {
		case wsOpClose:
			_ = c.WriteFrame(wsOpClose, nil)
			return wsOpClose, nil, io.EOF
		case wsOpPing:
			_ = c.WriteFrame(wsOpPong, payload)
			continue
		case wsOpPong:
			continue
		case wsOpText, wsOpBinary:
			msgOpcode = opcode
			msgBuf = append(msgBuf[:0], payload...)
			if fin {
				return msgOpcode, msgBuf, nil
			}
		case wsOpContinuation:
			msgBuf = append(msgBuf, payload...)
			if fin {
				return msgOpcode, msgBuf, nil
			}
		default:
			return 0, nil, fmt.Errorf("unsupported websocket opcode %d", opcode)
		}
	}
}

// Close sends a best-effort close frame and closes the underlying TCP socket.
func (c *WSConn) Close() error {
	return c.CloseWithCode(1000, "")
}

// CloseWithCode sends a best-effort RFC 6455 close frame carrying a status code (e.g. 4401) and closes the socket immediately.
func (c *WSConn) CloseWithCode(code uint16, reason string) error {
	c.writeMu.Lock()
	if !c.closed {
		c.closed = true
		_ = c.conn.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
		if code > 0 {
			if len(reason) > 120 {
				reason = reason[:120]
			}
			payloadLen := 2 + len(reason)
			frame := make([]byte, 2+payloadLen)
			frame[0] = 0x88
			frame[1] = byte(payloadLen)
			binary.BigEndian.PutUint16(frame[2:4], code)
			copy(frame[4:], reason)
			_, _ = c.rw.Write(frame)
		} else {
			_, _ = c.rw.Write([]byte{0x88, 0x00})
		}
		_ = c.rw.Flush()
	}
	c.writeMu.Unlock()
	return c.conn.Close()
}

func headerContainsToken(headerVal string, token string) bool {
	for _, part := range strings.Split(headerVal, ",") {
		if strings.EqualFold(strings.TrimSpace(part), token) {
			return true
		}
	}
	return false
}
