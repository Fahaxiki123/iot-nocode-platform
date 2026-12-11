package storage

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// PGConfig holds connection parameters for PostgreSQL 16.
type PGConfig struct {
	Host     string
	Port     int
	User     string
	Password string
	Database string
	Enabled  bool
}

// ResolvePGConfigFromEnv builds PGConfig from DATABASE_URL, PG_DSN, or DB_*/POSTGRES_* environment variables.
func ResolvePGConfigFromEnv() PGConfig {
	for _, key := range []string{"DATABASE_URL", "PG_DSN", "POSTGRES_URL"} {
		if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
			if cfg, err := ParsePGDSN(raw); err == nil {
				return cfg
			}
		}
	}
	host := firstEnv("DB_HOST", "POSTGRES_HOST", "PGHOST")
	if host == "" {
		return PGConfig{Enabled: false}
	}
	port := 5432
	if pStr := firstEnv("DB_PORT", "POSTGRES_PORT", "PGPORT"); pStr != "" {
		if p, err := strconv.Atoi(pStr); err == nil && p > 0 {
			port = p
		}
	}
	user := firstEnv("DB_USER", "POSTGRES_USER", "PGUSER")
	if user == "" {
		user = "iot_user"
	}
	pass := firstEnv("DB_PASSWORD", "POSTGRES_PASSWORD", "PGPASSWORD")
	db := firstEnv("DB_NAME", "POSTGRES_DB", "PGDATABASE")
	if db == "" {
		db = "iot_platform"
	}
	return PGConfig{
		Host:     host,
		Port:     port,
		User:     user,
		Password: pass,
		Database: db,
		Enabled:  true,
	}
}

// ParsePGDSN parses a postgres:// URL or key=value DSN string.
func ParsePGDSN(dsn string) (PGConfig, error) {
	dsn = strings.TrimSpace(dsn)
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return PGConfig{}, err
		}
		host := u.Hostname()
		port := 5432
		if u.Port() != "" {
			if p, err := strconv.Atoi(u.Port()); err == nil {
				port = p
			}
		}
		user := "postgres"
		pass := ""
		if u.User != nil {
			user = u.User.Username()
			pass, _ = u.User.Password()
		}
		db := strings.TrimPrefix(u.Path, "/")
		if db == "" {
			db = "iot_platform"
		}
		return PGConfig{
			Host:     host,
			Port:     port,
			User:     user,
			Password: pass,
			Database: db,
			Enabled:  host != "",
		}, nil
	}

	cfg := PGConfig{Port: 5432, User: "postgres", Database: "iot_platform"}
	for _, tok := range strings.Fields(dsn) {
		kv := strings.SplitN(tok, "=", 2)
		if len(kv) != 2 {
			continue
		}
		val := strings.Trim(kv[1], "'\"")
		switch strings.ToLower(kv[0]) {
		case "host":
			cfg.Host = val
		case "port":
			if p, err := strconv.Atoi(val); err == nil {
				cfg.Port = p
			}
		case "user":
			cfg.User = val
		case "password":
			cfg.Password = val
		case "dbname", "database":
			cfg.Database = val
		}
	}
	cfg.Enabled = cfg.Host != ""
	if !cfg.Enabled {
		return PGConfig{}, errors.New("missing host in DSN")
	}
	return cfg, nil
}

// PGRows holds a materialized result set from PostgreSQL.
type PGRows struct {
	Columns    []string
	Rows       [][]*string
	CommandTag string
}

// MapRows converts PGRows into a slice of columnName -> string/*string maps.
func (r PGRows) MapRows() []map[string]*string {
	out := make([]map[string]*string, 0, len(r.Rows))
	for _, row := range r.Rows {
		m := make(map[string]*string, len(r.Columns))
		for i, col := range r.Columns {
			if i < len(row) {
				m[col] = row[i]
			}
		}
		out = append(out, m)
	}
	return out
}

// PGPool manages a small pool of native PostgreSQL v3 wire-protocol connections.
type PGPool struct {
	cfg     PGConfig
	mu      sync.Mutex
	idle    []*pgConn
	maxIdle int
}

// NewPGPool creates a lightweight PostgreSQL v3 connection pool.
func NewPGPool(cfg PGConfig) *PGPool {
	return &PGPool{
		cfg:     cfg,
		maxIdle: 6,
	}
}

// Enabled reports whether a PostgreSQL host was configured.
func (p *PGPool) Enabled() bool {
	return p != nil && p.cfg.Enabled
}

// Ping verifies live connectivity to PostgreSQL.
func (p *PGPool) Ping(ctx context.Context) error {
	if !p.Enabled() {
		return errors.New("postgres not configured")
	}
	_, err := p.Query(ctx, "SELECT 1")
	return err
}

// Exec runs a SQL statement with optional $1..$n parameters.
func (p *PGPool) Exec(ctx context.Context, sql string, args ...any) (string, error) {
	res, err := p.Query(ctx, sql, args...)
	return res.CommandTag, err
}

// Query executes a SQL query and returns materialized text rows.
func (p *PGPool) Query(ctx context.Context, sql string, args ...any) (PGRows, error) {
	if !p.Enabled() {
		return PGRows{}, errors.New("postgres not configured")
	}
	conn, err := p.acquire(ctx)
	if err != nil {
		return PGRows{}, err
	}
	rows, qErr := conn.execQuery(ctx, sql, args...)
	if qErr != nil && conn.broken {
		_ = conn.close()
		return PGRows{}, qErr
	}
	p.release(conn)
	return rows, qErr
}

// Close closes all pooled connections.
func (p *PGPool) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	conns := p.idle
	p.idle = nil
	p.mu.Unlock()
	for _, c := range conns {
		_ = c.close()
	}
}

// ListenChannel maintains a dedicated PostgreSQL LISTEN connection for live schema reload notifications
// (e.g. pg_notify('nocode_schema_changed', ...) emitted by NocoBase / 03_nocode_bridge.sql).
func (p *PGPool) ListenChannel(ctx context.Context, channel string, onNotify func(payload string)) {
	if !p.Enabled() {
		return
	}
	for {
		if ctx.Err() != nil {
			return
		}
		conn, err := dialPGConn(ctx, p.cfg)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
				continue
			}
		}
		if _, err := conn.execQuery(ctx, "LISTEN "+channel); err != nil {
			_ = conn.close()
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
				continue
			}
		}

		for ctx.Err() == nil {
			_ = conn.netConn.SetReadDeadline(time.Now().Add(30 * time.Second))
			msgType, body, rErr := conn.readMessage()
			if rErr != nil {
				var ne net.Error
				if errors.As(rErr, &ne) && ne.Timeout() {
					// Periodic keepalive ping on LISTEN socket
					if _, pErr := conn.execQuery(ctx, "SELECT 1"); pErr != nil {
						break
					}
					continue
				}
				break
			}
			if msgType == 'A' {
				_, payload := parseNotificationBody(body)
				if onNotify != nil {
					onNotify(payload)
				}
			}
		}
		_ = conn.close()
	}
}

func (p *PGPool) acquire(ctx context.Context) (*pgConn, error) {
	p.mu.Lock()
	n := len(p.idle)
	if n > 0 {
		c := p.idle[n-1]
		p.idle = p.idle[:n-1]
		p.mu.Unlock()
		return c, nil
	}
	p.mu.Unlock()
	return dialPGConn(ctx, p.cfg)
}

func (p *PGPool) release(c *pgConn) {
	if c == nil || c.broken {
		if c != nil {
			_ = c.close()
		}
		return
	}
	p.mu.Lock()
	if len(p.idle) >= p.maxIdle {
		p.mu.Unlock()
		_ = c.close()
		return
	}
	p.idle = append(p.idle, c)
	p.mu.Unlock()
}

type pgConn struct {
	netConn net.Conn
	br      *bufio.Reader
	broken  bool
}

func dialPGConn(ctx context.Context, cfg PGConfig) (*pgConn, error) {
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	dialer := net.Dialer{Timeout: 4 * time.Second}
	nc, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	c := &pgConn{
		netConn: nc,
		br:      bufio.NewReaderSize(nc, 32*1024),
	}
	if err := c.handshake(cfg); err != nil {
		_ = nc.Close()
		return nil, err
	}
	return c, nil
}

func (c *pgConn) close() error {
	c.broken = true
	if c.netConn != nil {
		// Best-effort Terminate ('X') message
		_, _ = c.netConn.Write([]byte{'X', 0, 0, 0, 4})
		return c.netConn.Close()
	}
	return nil
}

func (c *pgConn) handshake(cfg PGConfig) error {
	_ = c.netConn.SetDeadline(time.Now().Add(8 * time.Second))
	defer func() { _ = c.netConn.SetDeadline(time.Time{}) }()

	var startup bytes.Buffer
	_ = binary.Write(&startup, binary.BigEndian, int32(196608)) // Protocol 3.0
	writeCString(&startup, "user")
	writeCString(&startup, cfg.User)
	writeCString(&startup, "database")
	writeCString(&startup, cfg.Database)
	writeCString(&startup, "client_encoding")
	writeCString(&startup, "UTF8")
	writeCString(&startup, "DateStyle")
	writeCString(&startup, "ISO, MDY")
	startup.WriteByte(0)

	var pkt bytes.Buffer
	_ = binary.Write(&pkt, binary.BigEndian, int32(startup.Len()+4))
	pkt.Write(startup.Bytes())
	if _, err := c.netConn.Write(pkt.Bytes()); err != nil {
		return err
	}

	var scram *scramClient
	for {
		typ, body, err := c.readMessage()
		if err != nil {
			return err
		}
		switch typ {
		case 'R':
			if len(body) < 4 {
				return errors.New("short pg auth message")
			}
			authCode := binary.BigEndian.Uint32(body[:4])
			switch authCode {
			case 0:
				// AuthenticationOk
			case 3:
				// Cleartext password
				var pw bytes.Buffer
				writeCString(&pw, cfg.Password)
				if err := c.writeTypedMessage('p', pw.Bytes()); err != nil {
					return err
				}
			case 5:
				// MD5 password
				if len(body) < 8 {
					return errors.New("short md5 salt")
				}
				salt := body[4:8]
				h1 := md5.Sum([]byte(cfg.Password + cfg.User))
				h1Hex := hex.EncodeToString(h1[:])
				h2Input := append([]byte(h1Hex), salt...)
				h2 := md5.Sum(h2Input)
				resp := "md5" + hex.EncodeToString(h2[:])
				var pw bytes.Buffer
				writeCString(&pw, resp)
				if err := c.writeTypedMessage('p', pw.Bytes()); err != nil {
					return err
				}
			case 10:
				// SASL (SCRAM-SHA-256)
				mechs := string(body[4:])
				if !strings.Contains(mechs, "SCRAM-SHA-256") {
					return fmt.Errorf("unsupported SASL mechanisms: %q", mechs)
				}
				scram, err = newSCRAMClient(cfg.Password)
				if err != nil {
					return err
				}
				first := scram.clientFirstMessage()
				var saslInit bytes.Buffer
				writeCString(&saslInit, "SCRAM-SHA-256")
				_ = binary.Write(&saslInit, binary.BigEndian, int32(len(first)))
				saslInit.WriteString(first)
				if err := c.writeTypedMessage('p', saslInit.Bytes()); err != nil {
					return err
				}
			case 11:
				// SASLContinue
				if scram == nil {
					return errors.New("unexpected SASLContinue")
				}
				finalMsg, err := scram.processServerFirst(string(body[4:]))
				if err != nil {
					return err
				}
				if err := c.writeTypedMessage('p', []byte(finalMsg)); err != nil {
					return err
				}
			case 12:
				// SASLFinal
				if scram == nil {
					return errors.New("unexpected SASLFinal")
				}
				if err := scram.verifyServerFinal(string(body[4:])); err != nil {
					return err
				}
			default:
				return fmt.Errorf("unsupported pg auth method code %d", authCode)
			}
		case 'E':
			return parsePGError(body)
		case 'Z':
			return nil
		default:
			// 'S' (ParameterStatus), 'K' (BackendKeyData), 'N' (NoticeResponse)
		}
	}
}

func (c *pgConn) execQuery(ctx context.Context, sql string, args ...any) (PGRows, error) {
	deadline := time.Now().Add(15 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = c.netConn.SetDeadline(deadline)
	defer func() { _ = c.netConn.SetDeadline(time.Time{}) }()

	if len(args) == 0 {
		var q bytes.Buffer
		writeCString(&q, sql)
		if err := c.writeTypedMessage('Q', q.Bytes()); err != nil {
			c.broken = true
			return PGRows{}, err
		}
	} else {
		var batch bytes.Buffer

		// Parse ('P')
		var pBuf bytes.Buffer
		pBuf.WriteByte(0) // unnamed statement
		writeCString(&pBuf, sql)
		_ = binary.Write(&pBuf, binary.BigEndian, int16(0))
		appendTypedMessage(&batch, 'P', pBuf.Bytes())

		// Bind ('B')
		var bBuf bytes.Buffer
		bBuf.WriteByte(0) // unnamed portal
		bBuf.WriteByte(0) // unnamed statement
		_ = binary.Write(&bBuf, binary.BigEndian, int16(0)) // all params text format
		_ = binary.Write(&bBuf, binary.BigEndian, int16(len(args)))
		for _, a := range args {
			encoded, isNull, err := formatPGTextParam(a)
			if err != nil {
				return PGRows{}, err
			}
			if isNull {
				_ = binary.Write(&bBuf, binary.BigEndian, int32(-1))
			} else {
				_ = binary.Write(&bBuf, binary.BigEndian, int32(len(encoded)))
				bBuf.Write(encoded)
			}
		}
		_ = binary.Write(&bBuf, binary.BigEndian, int16(1))
		_ = binary.Write(&bBuf, binary.BigEndian, int16(0)) // all result columns in text format
		appendTypedMessage(&batch, 'B', bBuf.Bytes())

		// Describe ('D') portal ""
		appendTypedMessage(&batch, 'D', []byte{'P', 0})

		// Execute ('E') portal "", unlimited rows (0)
		appendTypedMessage(&batch, 'E', []byte{0, 0, 0, 0, 0})

		// Sync ('S')
		appendTypedMessage(&batch, 'S', nil)

		if _, err := c.netConn.Write(batch.Bytes()); err != nil {
			c.broken = true
			return PGRows{}, err
		}
	}

	var result PGRows
	var queryErr error
	for {
		typ, body, err := c.readMessage()
		if err != nil {
			c.broken = true
			return result, err
		}
		switch typ {
		case 'T':
			result.Columns = parseRowDescription(body)
		case 'D':
			result.Rows = append(result.Rows, parseDataRow(body))
		case 'C':
			result.CommandTag = strings.TrimRight(string(body), "\x00")
		case 'E':
			queryErr = parsePGError(body)
		case 'Z':
			return result, queryErr
		default:
			// '1', '2', 'n', 'I', 'N', 'S', 'A'
		}
	}
}

func (c *pgConn) writeTypedMessage(typ byte, payload []byte) error {
	var buf bytes.Buffer
	appendTypedMessage(&buf, typ, payload)
	_, err := c.netConn.Write(buf.Bytes())
	return err
}

func appendTypedMessage(dst *bytes.Buffer, typ byte, payload []byte) {
	dst.WriteByte(typ)
	_ = binary.Write(dst, binary.BigEndian, int32(len(payload)+4))
	if len(payload) > 0 {
		dst.Write(payload)
	}
}

func (c *pgConn) readMessage() (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
		return 0, nil, err
	}
	msgType := hdr[0]
	length := int(binary.BigEndian.Uint32(hdr[1:5]))
	if length < 4 || length > 32*1024*1024 {
		return 0, nil, fmt.Errorf("invalid pg frame length %d", length)
	}
	body := make([]byte, length-4)
	if len(body) > 0 {
		if _, err := io.ReadFull(c.br, body); err != nil {
			return 0, nil, err
		}
	}
	return msgType, body, nil
}

func parseRowDescription(body []byte) []string {
	if len(body) < 2 {
		return nil
	}
	count := int(binary.BigEndian.Uint16(body[:2]))
	cols := make([]string, 0, count)
	off := 2
	for i := 0; i < count && off < len(body); i++ {
		nul := bytes.IndexByte(body[off:], 0)
		if nul < 0 {
			break
		}
		cols = append(cols, string(body[off:off+nul]))
		off += nul + 1 + 18 // 18 bytes of tableOID(4)+attrNum(2)+typeOID(4)+typeSize(2)+typeMod(4)+format(2)
	}
	return cols
}

func parseDataRow(body []byte) []*string {
	if len(body) < 2 {
		return nil
	}
	count := int(binary.BigEndian.Uint16(body[:2]))
	row := make([]*string, count)
	off := 2
	for i := 0; i < count && off+4 <= len(body); i++ {
		colLen := int(int32(binary.BigEndian.Uint32(body[off : off+4])))
		off += 4
		if colLen < 0 {
			row[i] = nil
			continue
		}
		if off+colLen > len(body) {
			break
		}
		s := string(body[off : off+colLen])
		row[i] = &s
		off += colLen
	}
	return row
}

func parsePGError(body []byte) error {
	var code, msg, detail string
	off := 0
	for off < len(body) && body[off] != 0 {
		fieldType := body[off]
		off++
		nul := bytes.IndexByte(body[off:], 0)
		if nul < 0 {
			break
		}
		val := string(body[off : off+nul])
		off += nul + 1
		switch fieldType {
		case 'C':
			code = val
		case 'M':
			msg = val
		case 'D':
			detail = val
		}
	}
	if detail != "" {
		return fmt.Errorf("postgres [%s]: %s (%s)", code, msg, detail)
	}
	return fmt.Errorf("postgres [%s]: %s", code, msg)
}

func parseNotificationBody(body []byte) (string, string) {
	if len(body) < 6 {
		return "", ""
	}
	rest := body[4:] // skip 4-byte backend PID
	nul1 := bytes.IndexByte(rest, 0)
	if nul1 < 0 {
		return "", ""
	}
	ch := string(rest[:nul1])
	rest = rest[nul1+1:]
	nul2 := bytes.IndexByte(rest, 0)
	if nul2 < 0 {
		return ch, string(rest)
	}
	return ch, string(rest[:nul2])
}

func formatPGTextParam(v any) ([]byte, bool, error) {
	if v == nil {
		return nil, true, nil
	}
	switch val := v.(type) {
	case string:
		return []byte(val), false, nil
	case *string:
		if val == nil {
			return nil, true, nil
		}
		return []byte(*val), false, nil
	case bool:
		if val {
			return []byte("true"), false, nil
		}
		return []byte("false"), false, nil
	case int:
		return []byte(strconv.Itoa(val)), false, nil
	case int64:
		return []byte(strconv.FormatInt(val, 10)), false, nil
	case *int64:
		if val == nil {
			return nil, true, nil
		}
		return []byte(strconv.FormatInt(*val, 10)), false, nil
	case uint16:
		return []byte(strconv.FormatUint(uint64(val), 10)), false, nil
	case float64:
		return []byte(strconv.FormatFloat(val, 'f', -1, 64)), false, nil
	case *float64:
		if val == nil {
			return nil, true, nil
		}
		return []byte(strconv.FormatFloat(*val, 'f', -1, 64)), false, nil
	case time.Time:
		if val.IsZero() {
			return nil, true, nil
		}
		return []byte(val.UTC().Format(time.RFC3339Nano)), false, nil
	case *time.Time:
		if val == nil || val.IsZero() {
			return nil, true, nil
		}
		return []byte(val.UTC().Format(time.RFC3339Nano)), false, nil
	case json.RawMessage:
		return []byte(val), false, nil
	case []byte:
		return val, false, nil
	default:
		b, err := json.Marshal(val)
		if err != nil {
			return nil, false, err
		}
		return b, false, nil
	}
}

func writeCString(buf *bytes.Buffer, s string) {
	buf.WriteString(strings.ReplaceAll(s, "\x00", ""))
	buf.WriteByte(0)
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

// --- Pure Go SCRAM-SHA-256 (RFC 5802) implementation for PostgreSQL 16 ---

type scramClient struct {
	password        string
	clientNonce     string
	clientFirstBare string
	expectedSrvSig  []byte
}

func newSCRAMClient(password string) (*scramClient, error) {
	raw := make([]byte, 18)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	nonce := base64.StdEncoding.EncodeToString(raw)
	bare := "n=,r=" + nonce
	return &scramClient{
		password:        password,
		clientNonce:     nonce,
		clientFirstBare: bare,
	}, nil
}

func (s *scramClient) clientFirstMessage() string {
	return "n,," + s.clientFirstBare
}

func (s *scramClient) processServerFirst(serverFirst string) (string, error) {
	var fullNonce, saltB64 string
	var iter int
	for _, part := range strings.Split(serverFirst, ",") {
		if strings.HasPrefix(part, "r=") {
			fullNonce = part[2:]
		} else if strings.HasPrefix(part, "s=") {
			saltB64 = part[2:]
		} else if strings.HasPrefix(part, "i=") {
			iter, _ = strconv.Atoi(part[2:])
		}
	}
	if !strings.HasPrefix(fullNonce, s.clientNonce) || saltB64 == "" || iter < 1 {
		return "", errors.New("invalid SCRAM-SHA-256 server-first-message")
	}
	salt, err := base64.StdEncoding.DecodeString(saltB64)
	if err != nil {
		return "", err
	}

	saltedPass := pbkdf2SHA256([]byte(s.password), salt, iter, 32)
	clientKey := hmacSHA256(saltedPass, []byte("Client Key"))
	storedKeyArr := sha256.Sum256(clientKey)
	storedKey := storedKeyArr[:]

	clientFinalNoProof := "c=biws,r=" + fullNonce
	authMsg := []byte(s.clientFirstBare + "," + serverFirst + "," + clientFinalNoProof)

	clientSig := hmacSHA256(storedKey, authMsg)
	proof := make([]byte, len(clientKey))
	for i := range clientKey {
		proof[i] = clientKey[i] ^ clientSig[i]
	}

	serverKey := hmacSHA256(saltedPass, []byte("Server Key"))
	s.expectedSrvSig = hmacSHA256(serverKey, authMsg)

	return clientFinalNoProof + ",p=" + base64.StdEncoding.EncodeToString(proof), nil
}

func (s *scramClient) verifyServerFinal(serverFinal string) error {
	if !strings.HasPrefix(serverFinal, "v=") {
		return fmt.Errorf("SCRAM server final error: %s", serverFinal)
	}
	sig, err := base64.StdEncoding.DecodeString(serverFinal[2:])
	if err != nil {
		return err
	}
	if !hmac.Equal(sig, s.expectedSrvSig) {
		return errors.New("SCRAM server signature mismatch")
	}
	return nil
}

func hmacSHA256(key, data []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return mac.Sum(nil)
}

func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	numBlocks := (keyLen + sha256.Size - 1) / sha256.Size
	out := make([]byte, 0, numBlocks*sha256.Size)
	var blockIdx [4]byte
	for block := 1; block <= numBlocks; block++ {
		binary.BigEndian.PutUint32(blockIdx[:], uint32(block))
		mac := hmac.New(sha256.New, password)
		mac.Write(salt)
		mac.Write(blockIdx[:])
		u := mac.Sum(nil)
		t := make([]byte, len(u))
		copy(t, u)
		for i := 1; i < iter; i++ {
			mac.Reset()
			mac.Write(u)
			u = mac.Sum(u[:0])
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}
