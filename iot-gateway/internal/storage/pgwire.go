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
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
)

// PGConfig holds connection parameters for one PostgreSQL 16 role.
type PGConfig struct {
	Host        string
	Port        int
	User        string
	Password    string
	Database    string
	Enabled     bool
	SSLMode     string
	SSLRootCert string
	configErr   error
}

// MultiRolePGConfigs separates migrator/owner DDL, background telemetry ingestor, and RLS-enforced app query roles (#3).
type MultiRolePGConfigs struct {
	App      PGConfig // iot_app (NOSUPERUSER NOBYPASSRLS, FORCE RLS via transactional set_config)
	Ingest   PGConfig // iot_ingestor (background batch ingest, WAL replay, LISTEN)
	Migrator PGConfig // iot_migrator (SECURITY DEFINER dynamic DDL, partitions, auth directory sync)
}

// ResolveMultiRolePGConfigsFromEnv resolves role-separated DSNs (iot_app / iot_ingestor / iot_migrator)
// with clean fallback to DB_HOST/DB_PORT role defaults when per-role DSNs are omitted.
func ResolveMultiRolePGConfigsFromEnv() MultiRolePGConfigs {
	base := ResolvePGConfigFromEnv()
	hasExplicitSingleURL := firstEnv("DATABASE_URL", "PG_DSN", "POSTGRES_URL") != ""
	hasExplicitSingleUser := firstEnv("DB_USER", "POSTGRES_USER", "PGUSER") != ""

	parseOverride := func(dsnKeys []string, userKey, passKey, defaultRoleUser, defaultRolePass string) PGConfig {
		for _, k := range dsnKeys {
			if raw := strings.TrimSpace(os.Getenv(k)); raw != "" {
				return pgConfigFromDSN(raw)
			}
		}
		if !base.Enabled {
			return PGConfig{Enabled: false}
		}
		out := base
		if u := strings.TrimSpace(os.Getenv(userKey)); u != "" {
			out.User = u
		} else if !hasExplicitSingleURL && !hasExplicitSingleUser && defaultRoleUser != "" {
			out.User = defaultRoleUser
		}
		if p := os.Getenv(passKey); p != "" {
			out.Password = p
		} else if !hasExplicitSingleURL && !hasExplicitSingleUser && firstEnvRaw("DB_PASSWORD", "POSTGRES_PASSWORD", "PGPASSWORD") == "" && defaultRolePass != "" {
			out.Password = defaultRolePass
		}
		return out
	}

	migrator := parseOverride([]string{"MIGRATOR_DATABASE_URL", "DDL_DATABASE_URL"}, "DB_MIGRATOR_USER", "DB_MIGRATOR_PASSWORD", "iot_migrator", "iot_migrator_2026")
	ingest := parseOverride([]string{"INGEST_DATABASE_URL"}, "DB_INGEST_USER", "DB_INGEST_PASSWORD", "iot_ingestor", "iot_ingestor_2026")
	app := parseOverride([]string{"APP_DATABASE_URL"}, "DB_APP_USER", "DB_APP_PASSWORD", "iot_app", "iot_app_2026")

	return MultiRolePGConfigs{
		App:      app,
		Ingest:   ingest,
		Migrator: migrator,
	}
}

// ResolvePGConfigFromEnv builds base PGConfig from DATABASE_URL, PG_DSN, or DB_*/POSTGRES_* environment variables.
func ResolvePGConfigFromEnv() PGConfig {
	for _, key := range []string{"DATABASE_URL", "PG_DSN", "POSTGRES_URL"} {
		if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
			return pgConfigFromDSN(raw)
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
		user = "iot_app"
	}
	pass := firstEnvRaw("DB_PASSWORD", "POSTGRES_PASSWORD", "PGPASSWORD")
	db := firstEnv("DB_NAME", "POSTGRES_DB", "PGDATABASE")
	if db == "" {
		db = "iot_platform"
	}
	return PGConfig{
		SSLMode:     firstEnv("DB_SSLMODE", "PGSSLMODE"),
		SSLRootCert: firstEnv("DB_SSLROOTCERT", "PGSSLROOTCERT"),
		Host:        host,
		Port:        port,
		User:        user,
		Password:    pass,
		Database:    db,
		Enabled:     true,
	}
}

// ParsePGDSN parses a postgres:// URL (safely supporting unescaped '#', '!', '?' inside passwords!) or key=value DSN string.
func ParsePGDSN(dsn string) (PGConfig, error) {
	dsn = strings.TrimSpace(dsn)
	var rest string
	switch {
	case strings.HasPrefix(dsn, "postgres://"):
		rest = dsn[len("postgres://"):]
	case strings.HasPrefix(dsn, "postgresql://"):
		rest = dsn[len("postgresql://"):]
	}

	if rest != "" {
		var opts url.Values
		// Split authority+path from ?query BEFORE '#' can be misinterpreted as a URL fragment!
		if qIdx := strings.LastIndexByte(rest, '?'); qIdx >= 0 && !strings.Contains(rest[qIdx:], "@") {
			var err error
			opts, err = url.ParseQuery(rest[qIdx+1:])
			if err != nil || len(opts["sslmode"]) > 1 || len(opts["sslrootcert"]) > 1 {
				return PGConfig{}, errors.New("invalid postgres URL options")
			}
			rest = rest[:qIdx]
		}
		user := "postgres"
		pass := ""
		hostAndPath := rest
		if atIdx := strings.LastIndexByte(rest, '@'); atIdx >= 0 {
			userinfo := rest[:atIdx]
			hostAndPath = rest[atIdx+1:]
			if cIdx := strings.IndexByte(userinfo, ':'); cIdx >= 0 {
				uDec, uErr := url.PathUnescape(userinfo[:cIdx])
				if uErr == nil {
					user = uDec
				} else {
					user = userinfo[:cIdx]
				}
				pRaw := userinfo[cIdx+1:]
				if pDec, pErr := url.PathUnescape(pRaw); pErr == nil {
					pass = pDec
				} else {
					pass = pRaw
				}
			} else if uDec, uErr := url.PathUnescape(userinfo); uErr == nil {
				user = uDec
			} else {
				user = userinfo
			}
		}

		hostPort := hostAndPath
		db := "iot_platform"
		if slIdx := strings.IndexByte(hostAndPath, '/'); slIdx >= 0 {
			hostPort = hostAndPath[:slIdx]
			if d := strings.TrimSpace(hostAndPath[slIdx+1:]); d != "" {
				db = d
			}
		}

		host := hostPort
		port := 5432
		if h, pStr, err := net.SplitHostPort(hostPort); err == nil {
			host = strings.Trim(h, "[]")
			if p, pErr := strconv.Atoi(pStr); pErr == nil && p > 0 {
				port = p
			}
		} else {
			host = strings.Trim(hostPort, "[]")
		}
		if host == "" {
			return PGConfig{}, errors.New("missing host in postgres URL")
		}
		return PGConfig{
			SSLMode:     opts.Get("sslmode"),
			SSLRootCert: opts.Get("sslrootcert"),
			Host:        host,
			Port:        port,
			User:        user,
			Password:    pass,
			Database:    db,
			Enabled:     true,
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
		case "sslmode":
			cfg.SSLMode = val
		case "sslrootcert":
			cfg.SSLRootCert = val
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

// PGError wraps a PostgreSQL ErrorResponse with its SQLSTATE 5-char code (e.g. "22P02", "23505", "42501").
type PGError struct {
	Code    string
	Message string
	Detail  string
}

func (e *PGError) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("postgres [%s]: %s (%s)", e.Code, e.Message, e.Detail)
	}
	return fmt.Sprintf("postgres [%s]: %s", e.Code, e.Message)
}

// IsPermanentDataError returns true for SQLSTATE class 22 (Data Exception), 23 (Integrity Constraint Violation),
// or 42 (Syntax/Access Rule Error) so poisoned WAL records are quarantined rather than causing permanent head-of-line blocking.
func IsPermanentDataError(err error) bool {
	var pgErr *PGError
	if !errors.As(err, &pgErr) {
		return false
	}
	if len(pgErr.Code) < 2 {
		return false
	}
	prefix := pgErr.Code[:2]
	return prefix == "22" || prefix == "23" || prefix == "42"
}

// PGRows holds a materialized result set from PostgreSQL.
type PGRows struct {
	Columns    []string
	Rows       [][]*string
	CommandTag string
}

// MapRows converts PGRows into a slice of columnName -> *string maps.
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

// PGPool manages a bounded pool of native PostgreSQL v3 wire-protocol connections (capped by maxOpen semaphore).
type PGPool struct {
	cfg     PGConfig
	sem     chan struct{}
	mu      sync.Mutex
	idle    []*pgConn
	maxIdle int
}

// NewPGPool creates a bounded PostgreSQL v3 connection pool (maxOpen=16, maxIdle=6).
func NewPGPool(cfg PGConfig) *PGPool {
	const maxOpen = 16
	return &PGPool{
		cfg:     cfg,
		sem:     make(chan struct{}, maxOpen),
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
		p.discard(conn)
		return PGRows{}, qErr
	}
	p.release(conn)
	return rows, qErr
}

// QueryAsAccount executes sql inside an explicit transaction with transaction-local `app.current_account`
// (`SELECT set_config('app.current_account', $1, true)`), guaranteeing zero session-identity bleed across pooled connections (#3)!
func (p *PGPool) QueryAsAccount(ctx context.Context, account string, sql string, args ...any) (PGRows, error) {
	if !p.Enabled() {
		return PGRows{}, errors.New("postgres not configured")
	}
	acct := strings.TrimSpace(account)
	if acct == "" {
		return PGRows{}, errors.New("missing account for RLS-scoped query")
	}
	conn, err := p.acquire(ctx)
	if err != nil {
		return PGRows{}, err
	}
	if _, bErr := conn.execQuery(ctx, "BEGIN"); bErr != nil {
		p.discard(conn)
		return PGRows{}, bErr
	}
	if _, sErr := conn.execQuery(ctx, "SELECT set_config('app.current_account', $1, true)", acct); sErr != nil {
		_, _ = conn.execQuery(ctx, "ROLLBACK")
		if conn.broken {
			p.discard(conn)
		} else {
			p.release(conn)
		}
		return PGRows{}, sErr
	}
	rows, qErr := conn.execQuery(ctx, sql, args...)
	if qErr != nil {
		_, _ = conn.execQuery(ctx, "ROLLBACK")
		if conn.broken {
			p.discard(conn)
		} else {
			p.release(conn)
		}
		return PGRows{}, qErr
	}
	if _, cErr := conn.execQuery(ctx, "COMMIT"); cErr != nil {
		p.discard(conn)
		return PGRows{}, cErr
	}
	p.release(conn)
	return rows, nil
}

// ExecAsAccount runs a DML statement inside a transaction-local `app.current_account` RLS scope.
func (p *PGPool) ExecAsAccount(ctx context.Context, account string, sql string, args ...any) (string, error) {
	res, err := p.QueryAsAccount(ctx, account, sql, args...)
	return res.CommandTag, err
}

// RunAsAccountRepeatableRead runs multiple read queries inside a single REPEATABLE READ READ ONLY transaction
// scoped to `app.current_account`, ensuring 100% snapshot consistency across COUNT(*) and paginated/chunked export reads (#3, #13).
func (p *PGPool) RunAsAccountRepeatableRead(
	ctx context.Context,
	account string,
	fn func(queryFn func(sql string, args ...any) (PGRows, error)) error,
) error {
	if !p.Enabled() {
		return errors.New("postgres not configured")
	}
	acct := strings.TrimSpace(account)
	if acct == "" {
		return errors.New("missing account for RLS-scoped query")
	}
	conn, err := p.acquire(ctx)
	if err != nil {
		return err
	}
	if _, bErr := conn.execQuery(ctx, "BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY"); bErr != nil {
		p.discard(conn)
		return bErr
	}
	if _, sErr := conn.execQuery(ctx, "SELECT set_config('app.current_account', $1, true)", acct); sErr != nil {
		_, _ = conn.execQuery(ctx, "ROLLBACK")
		if conn.broken {
			p.discard(conn)
		} else {
			p.release(conn)
		}
		return sErr
	}

	fnErr := fn(func(sql string, args ...any) (PGRows, error) {
		return conn.execQuery(ctx, sql, args...)
	})
	if fnErr != nil {
		_, _ = conn.execQuery(ctx, "ROLLBACK")
		if conn.broken {
			p.discard(conn)
		} else {
			p.release(conn)
		}
		return fnErr
	}
	if _, cErr := conn.execQuery(ctx, "COMMIT"); cErr != nil {
		p.discard(conn)
		return cErr
	}
	p.release(conn)
	return nil
}

// Close closes all idle pooled connections.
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

// ListenChannel maintains a dedicated PostgreSQL LISTEN connection for live schema reload notifications,
// preserving any NotificationResponse ('A') frames arriving even during SELECT 1 keepalive pings!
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
			case <-time.After(4 * time.Second):
				continue
			}
		}
		conn.onAsyncNotify = func(ch, payload string) {
			if ch == channel && onNotify != nil {
				onNotify(payload)
			}
		}
		if _, err := conn.execQuery(ctx, "LISTEN "+channel); err != nil {
			_ = conn.close()
			select {
			case <-ctx.Done():
				return
			case <-time.After(4 * time.Second):
				continue
			}
		}

		for ctx.Err() == nil {
			_ = conn.netConn.SetReadDeadline(time.Now().Add(25 * time.Second))
			msgType, body, rErr := conn.readMessage()
			if rErr != nil {
				var ne net.Error
				if errors.As(rErr, &ne) && ne.Timeout() {
					// Keepalive query; any interleaved 'A' notification is dispatched via conn.onAsyncNotify!
					if _, pErr := conn.execQuery(ctx, "SELECT 1"); pErr != nil {
						break
					}
					continue
				}
				break
			}
			if msgType == 'A' {
				ch, payload := parseNotificationBody(body)
				if ch == channel && onNotify != nil {
					onNotify(payload)
				}
			}
		}
		_ = conn.close()
	}
}

func (p *PGPool) acquire(ctx context.Context) (*pgConn, error) {
	select {
	case p.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	p.mu.Lock()
	n := len(p.idle)
	if n > 0 {
		c := p.idle[n-1]
		p.idle = p.idle[:n-1]
		p.mu.Unlock()
		return c, nil
	}
	p.mu.Unlock()

	c, err := dialPGConn(ctx, p.cfg)
	if err != nil {
		<-p.sem
		return nil, err
	}
	return c, nil
}

func (p *PGPool) discard(c *pgConn) {
	if c != nil {
		_ = c.close()
	}
	<-p.sem
}

func (p *PGPool) release(c *pgConn) {
	if c == nil || c.broken {
		p.discard(c)
		return
	}
	p.mu.Lock()
	if len(p.idle) >= p.maxIdle {
		p.mu.Unlock()
		_ = c.close()
		<-p.sem
		return
	}
	p.idle = append(p.idle, c)
	p.mu.Unlock()
	<-p.sem
}

type pgConn struct {
	netConn       net.Conn
	br            *bufio.Reader
	broken        bool
	onAsyncNotify func(channel, payload string)
}

func dialPGConn(ctx context.Context, cfg PGConfig) (*pgConn, error) {
	if cfg.configErr != nil {
		return nil, cfg.configErr
	}
	tlsConfig, err := cfg.tlsConfig()
	if err != nil {
		return nil, err
	}
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	dialer := net.Dialer{Timeout: 4 * time.Second}
	nc, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(8 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = nc.SetDeadline(deadline)
	if tlsConfig != nil {
		secure, err := pgStartTLS(ctx, nc, tlsConfig)
		if err != nil {
			_ = nc.Close()
			return nil, err
		}
		nc = secure
	}
	c := &pgConn{
		netConn: nc,
		br:      bufio.NewReaderSize(nc, 32*1024),
	}
	if err := c.handshake(cfg); err != nil {
		_ = nc.Close()
		return nil, err
	}
	_ = nc.SetDeadline(time.Time{})
	return c, nil
}

func (c *pgConn) close() error {
	c.broken = true
	if c.netConn != nil {
		_ = c.netConn.SetWriteDeadline(time.Now().Add(time.Second))
		_, _ = c.netConn.Write([]byte{'X', 0, 0, 0, 4})
		return c.netConn.Close()
	}
	return nil
}

func (c *pgConn) handshake(cfg PGConfig) error {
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
	writeCString(&startup, "TimeZone")
	writeCString(&startup, "UTC")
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
				var pw bytes.Buffer
				writeCString(&pw, cfg.Password)
				if err := c.writeTypedMessage('p', pw.Bytes()); err != nil {
					return err
				}
			case 5:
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
		}
	}
}

func (c *pgConn) execQuery(ctx context.Context, sql string, args ...any) (PGRows, error) {
	deadline := time.Now().Add(20 * time.Second)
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
		pBuf.WriteByte(0)
		writeCString(&pBuf, sql)
		_ = binary.Write(&pBuf, binary.BigEndian, int16(0))
		appendTypedMessage(&batch, 'P', pBuf.Bytes())

		// Bind ('B')
		var bBuf bytes.Buffer
		bBuf.WriteByte(0)
		bBuf.WriteByte(0)
		_ = binary.Write(&bBuf, binary.BigEndian, int16(0))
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
		_ = binary.Write(&bBuf, binary.BigEndian, int16(0))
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
		case 'A':
			// Preserve asynchronous LISTEN/NOTIFY frames arriving during queries!
			if c.onAsyncNotify != nil {
				ch, payload := parseNotificationBody(body)
				c.onAsyncNotify(ch, payload)
			}
		case 'Z':
			return result, queryErr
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
	if length < 4 || length > 64*1024*1024 {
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
		off += nul + 1 + 18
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
	return &PGError{Code: code, Message: msg, Detail: detail}
}

func parseNotificationBody(body []byte) (string, string) {
	if len(body) < 6 {
		return "", ""
	}
	rest := body[4:]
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

// formatPGTextParam encodes Go parameters into PostgreSQL text wire representation,
// guaranteeing ALL nil pointers (including typed nil *int, *bool, *float64, *string, *time.Time, etc.)
// serialize as SQL NULL (wire length -1), NEVER as JSON text "null" (#9)!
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
	case *bool:
		if val == nil {
			return nil, true, nil
		}
		if *val {
			return []byte("true"), false, nil
		}
		return []byte("false"), false, nil
	case int:
		return []byte(strconv.Itoa(val)), false, nil
	case *int:
		if val == nil {
			return nil, true, nil
		}
		return []byte(strconv.Itoa(*val)), false, nil
	case int32:
		return []byte(strconv.FormatInt(int64(val), 10)), false, nil
	case *int32:
		if val == nil {
			return nil, true, nil
		}
		return []byte(strconv.FormatInt(int64(*val), 10)), false, nil
	case int64:
		return []byte(strconv.FormatInt(val, 10)), false, nil
	case *int64:
		if val == nil {
			return nil, true, nil
		}
		return []byte(strconv.FormatInt(*val, 10)), false, nil
	case uint16:
		return []byte(strconv.FormatUint(uint64(val), 10)), false, nil
	case *uint16:
		if val == nil {
			return nil, true, nil
		}
		return []byte(strconv.FormatUint(uint64(*val), 10)), false, nil
	case uint32:
		return []byte(strconv.FormatUint(uint64(val), 10)), false, nil
	case *uint32:
		if val == nil {
			return nil, true, nil
		}
		return []byte(strconv.FormatUint(uint64(*val), 10)), false, nil
	case float32:
		return []byte(strconv.FormatFloat(float64(val), 'f', -1, 32)), false, nil
	case *float32:
		if val == nil {
			return nil, true, nil
		}
		return []byte(strconv.FormatFloat(float64(*val), 'f', -1, 32)), false, nil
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
		if len(val) == 0 {
			return nil, true, nil
		}
		return []byte(val), false, nil
	case []byte:
		if val == nil {
			return nil, true, nil
		}
		return val, false, nil
	default:
		rv := reflect.ValueOf(v)
		switch rv.Kind() {
		case reflect.Ptr, reflect.Interface, reflect.Slice, reflect.Map:
			if rv.IsNil() {
				return nil, true, nil
			}
			if rv.Kind() == reflect.Ptr {
				return formatPGTextParam(rv.Elem().Interface())
			}
		}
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

func firstEnvRaw(keys ...string) string {
	for _, k := range keys {
		if v, ok := os.LookupEnv(k); ok && v != "" {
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
