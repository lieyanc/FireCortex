package server

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

// ListenConfig configures the network listener (Unix Domain Socket or TCP + optional TLS/mTLS).
type ListenConfig struct {
	Address     string
	TLSCertFile string
	TLSKeyFile  string
	TLSClientCA string
}

// Listener wraps a net.Listener with clean Unix socket cleanup on Close.
type Listener struct {
	net.Listener
	unixPath string
}

// Close closes the underlying listener and removes any created Unix Domain Socket file.
func (l *Listener) Close() error {
	err := l.Listener.Close()
	if l.unixPath != "" {
		_ = os.Remove(l.unixPath)
	}
	return err
}

// Listen creates a Unix Domain Socket or TCP (optionally TLS / mTLS) listener.
func Listen(cfg ListenConfig) (*Listener, error) {
	addr := strings.TrimSpace(cfg.Address)
	if addr == "" {
		return nil, fmt.Errorf("listen address is required")
	}

	if strings.HasPrefix(addr, "unix://") || strings.HasPrefix(addr, "unix:") {
		sockPath := strings.TrimPrefix(addr, "unix://")
		sockPath = strings.TrimPrefix(sockPath, "unix:")
		if sockPath == "" {
			return nil, fmt.Errorf("unix socket path is empty")
		}
		if err := os.MkdirAll(filepath.Dir(sockPath), 0o750); err != nil {
			return nil, fmt.Errorf("create unix socket parent dir: %w", err)
		}
		// Remove stale socket file if present.
		if info, err := os.Lstat(sockPath); err == nil {
			if info.Mode()&os.ModeSocket != 0 {
				_ = os.Remove(sockPath)
			} else {
				return nil, fmt.Errorf("refusing to overwrite non-socket file at %q", sockPath)
			}
		}
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			return nil, fmt.Errorf("listen unix %q: %w", sockPath, err)
		}
		if err := os.Chmod(sockPath, 0o660); err != nil {
			_ = ln.Close()
			_ = os.Remove(sockPath)
			return nil, fmt.Errorf("chmod unix socket %q: %w", sockPath, err)
		}
		return &Listener{Listener: ln, unixPath: sockPath}, nil
	}

	requireTLS := false
	switch {
	case strings.HasPrefix(addr, "https://"):
		requireTLS = true
		addr = strings.TrimPrefix(addr, "https://")
	case strings.HasPrefix(addr, "http://"):
		addr = strings.TrimPrefix(addr, "http://")
	}

	hasCert := strings.TrimSpace(cfg.TLSCertFile) != ""
	hasKey := strings.TrimSpace(cfg.TLSKeyFile) != ""
	hasClientCA := strings.TrimSpace(cfg.TLSClientCA) != ""

	if hasCert != hasKey {
		return nil, fmt.Errorf("both --tls-cert and --tls-key must be provided together")
	}
	if hasClientCA && !hasCert {
		return nil, fmt.Errorf("--tls-client-ca requires --tls-cert and --tls-key")
	}
	if requireTLS && !hasCert {
		return nil, fmt.Errorf("https:// listen address requires --tls-cert and --tls-key")
	}

	baseLn, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen tcp %q: %w", addr, err)
	}

	if !hasCert {
		return &Listener{Listener: baseLn}, nil
	}

	tlsCfg, err := buildTLSConfig(cfg.TLSCertFile, cfg.TLSKeyFile, cfg.TLSClientCA)
	if err != nil {
		_ = baseLn.Close()
		return nil, err
	}
	return &Listener{Listener: tls.NewListener(baseLn, tlsCfg)}, nil
}

func buildTLSConfig(certFile, keyFile, clientCAFile string) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load server TLS keypair: %w", err)
	}
	tlsCfg := &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{cert},
	}
	if strings.TrimSpace(clientCAFile) != "" {
		caPEM, err := os.ReadFile(clientCAFile)
		if err != nil {
			return nil, fmt.Errorf("read TLS client CA: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caPEM) {
			return nil, fmt.Errorf("parse TLS client CA PEM: no certificates found")
		}
		tlsCfg.ClientCAs = pool
		tlsCfg.ClientAuth = tls.RequireAndVerifyClientCert
	}
	return tlsCfg, nil
}
