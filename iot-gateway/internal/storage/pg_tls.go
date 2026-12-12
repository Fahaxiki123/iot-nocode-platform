package storage

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
)

// A malformed explicit DSN must not silently fall back to a plaintext
// connection or to a standalone gateway with demo users.
func pgConfigFromDSN(raw string) PGConfig {
	cfg, err := ParsePGDSN(raw)
	if err != nil {
		return PGConfig{Enabled: true, configErr: err}
	}
	if cfg.SSLMode == "" {
		cfg.SSLMode = firstEnv("DB_SSLMODE", "PGSSLMODE")
	}
	if cfg.SSLRootCert == "" {
		cfg.SSLRootCert = firstEnv("DB_SSLROOTCERT", "PGSSLROOTCERT")
	}
	return cfg
}

func (cfg PGConfig) tlsConfig() (*tls.Config, error) {
	mode := strings.ToLower(strings.TrimSpace(cfg.SSLMode))
	if mode == "" && cfg.SSLRootCert != "" {
		mode = "verify-full"
	}
	switch mode {
	case "", "disable":
		return nil, nil
	case "verify-full", "require":
		// Even 'require' validates the chain and server name. No insecure
		// opportunistic downgrade to plaintext or unverified TLS is supported.
	default:
		return nil, errors.New("unsupported postgres sslmode: use verify-full, require or disable")
	}
	t := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: cfg.Host}
	if cfg.SSLRootCert != "" && cfg.SSLRootCert != "system" {
		pem, err := os.ReadFile(cfg.SSLRootCert)
		if err != nil {
			return nil, fmt.Errorf("postgres SSL root certificate: %w", err)
		}
		t.RootCAs = x509.NewCertPool()
		if !t.RootCAs.AppendCertsFromPEM(pem) {
			return nil, errors.New("invalid postgres SSL root certificate")
		}
	}
	return t, nil
}

// PostgreSQL v3 SSLRequest precedes startup. Read exactly one byte from
// the raw connection and only send startup parameters inside verified TLS.
func pgStartTLS(ctx context.Context, nc net.Conn, cfg *tls.Config) (net.Conn, error) {
	var req [8]byte
	binary.BigEndian.PutUint32(req[:4], 8)
	binary.BigEndian.PutUint32(req[4:], 80877103)
	if _, err := nc.Write(req[:]); err != nil {
		return nil, err
	}
	var reply [1]byte
	if _, err := io.ReadFull(nc, reply[:]); err != nil {
		return nil, err
	}
	if reply[0] != 'S' {
		return nil, errors.New("postgres server did not accept required TLS")
	}
	secure := tls.Client(nc, cfg)
	if err := secure.HandshakeContext(ctx); err != nil {
		return nil, fmt.Errorf("postgres TLS: %w", err)
	}
	return secure, nil
}
