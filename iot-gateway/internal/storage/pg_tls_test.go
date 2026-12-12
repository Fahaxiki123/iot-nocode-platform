package storage

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPGTLSConfiguration(t *testing.T) {
	for _, dsn := range []string{
		"postgres://iot_app:a#b?c@db.test:5433/iot?sslmode=verify-full&sslrootcert=service%20ca.pem",
		"postgresql://iot_app:a%23b%3Fc@db.test:5433/iot?sslrootcert=service%20ca.pem&sslmode=verify-full",
	} {
		c, err := ParsePGDSN(dsn)
		if err != nil || c.Host != "db.test" || c.Port != 5433 || c.Password != "a#b?c" || c.SSLMode != "verify-full" || c.SSLRootCert != "service ca.pem" {
			t.Fatalf("incorrect URL handling: %v", err)
		}
	}
	c, err := ParsePGDSN("user=iot_app host=db.test dbname=iot sslmode=require sslrootcert=system")
	if err != nil {
		t.Fatal(err)
	}
	secure, err := c.tlsConfig()
	if err != nil || secure == nil || secure.ServerName != "db.test" || secure.InsecureSkipVerify || secure.MinVersion < tls.VersionTLS12 {
		t.Fatal("required TLS must validate server identity")
	}
	t.Setenv("DB_SSLMODE", "verify-full")
	t.Setenv("DB_SSLROOTCERT", "roots.pem")
	t.Setenv("DATABASE_URL", "postgres://db.test/iot")
	inherited := ResolvePGConfigFromEnv()
	if inherited.SSLRootCert != "roots.pem" || inherited.SSLMode != "verify-full" {
		t.Fatal("environment TLS settings dropped")
	}
	t.Setenv("APP_DATABASE_URL", "postgres://db.test/iot?sslmode=verify-full&sslmode=disable")
	bad := ResolveMultiRolePGConfigsFromEnv().App
	if !bad.Enabled || bad.configErr == nil {
		t.Fatal("invalid explicit role DSN silently ignored")
	}
	c.SSLMode = "prefer"
	if _, err := c.tlsConfig(); err == nil {
		t.Fatal("unexpected plaintext fallback")
	}
	c.SSLMode = "verify-full"
	c.SSLRootCert = filepath.Join(t.TempDir(), "invalid.pem")
	if err := os.WriteFile(c.SSLRootCert, []byte("invalid certificate"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.tlsConfig(); err == nil {
		t.Fatal("invalid root accepted")
	}
}

func TestPGTLSHandshake(t *testing.T) {
	// Reuse the standard library's temporary server certificate, not its HTTP handler.
	fixture := httptest.NewTLSServer(nil)
	defer fixture.Close()
	roots := filepath.Join(t.TempDir(), "root.pem")
	if err := os.WriteFile(roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: fixture.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, host string
		response   byte
		valid      bool
	}{
		{"trusted", "127.0.0.1", 'S', true},
		{"wrong_host", "invalid.example", 'S', false},
		{"refused", "127.0.0.1", 'N', false},
		{"unexpected_response", "127.0.0.1", 'E', false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, server := net.Pipe()
			defer client.Close()
			deadline := time.Now().Add(3 * time.Second)
			_ = client.SetDeadline(deadline)
			_ = server.SetDeadline(deadline)
			done := make(chan error, 1)
			go func() {
				defer server.Close()
				var request [8]byte
				if _, err := io.ReadFull(server, request[:]); err != nil {
					done <- err
					return
				}
				if binary.BigEndian.Uint32(request[:4]) != 8 || binary.BigEndian.Uint32(request[4:]) != 80877103 {
					done <- errors.New("unexpected SSLRequest")
					return
				}
				if _, err := server.Write([]byte{tc.response}); err != nil {
					done <- err
					return
				}
				if tc.response != 'S' {
					var b [1]byte
					n, err := server.Read(b[:])
					if n != 0 || !errors.Is(err, io.EOF) {
						done <- errors.New("unexpected startup on plaintext connection")
						return
					}
					done <- nil
					return
				}
				s := tls.Server(server, fixture.TLS.Clone())
				err := s.Handshake()
				if !tc.valid && err != nil {
					err = nil
				}
				done <- err
			}()
			cfg, err := (PGConfig{Host: tc.host, SSLMode: "verify-full", SSLRootCert: roots}).tlsConfig()
			if err != nil {
				t.Fatal(err)
			}
			secure, err := pgStartTLS(context.Background(), client, cfg)
			_ = client.Close()
			if tc.valid != (err == nil) || tc.valid != (secure != nil) {
				t.Fatalf("valid=%t err=%v", tc.valid, err)
			}
			if tc.name == "wrong_host" {
				var hostErr x509.HostnameError
				if !errors.As(err, &hostErr) {
					t.Fatalf("unexpected certificate error: %v", err)
				}
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
