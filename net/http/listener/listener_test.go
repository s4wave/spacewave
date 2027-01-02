package bifrost_http_listener

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/core"
	"github.com/sirupsen/logrus"
)

// writeTestCert writes a self-signed certificate and its key to dir and returns
// their paths.
func writeTestCert(t *testing.T, dir string) (certFile, keyFile string) {
	// Sign a certificate with a fresh key.
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	cert, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	keyData, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}

	// Write both as PEM files.
	certFile, keyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyData}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

// TestFactoryServesTLS checks that a controller built from a config with a
// certificate serves https rather than plain http.
func TestFactoryServesTLS(t *testing.T) {
	// Reserve an address for the listener.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	// Construct the controller from its config.
	le := logrus.NewEntry(logrus.New())
	b, _, err := core.NewCoreBus(t.Context(), le)
	if err != nil {
		t.Fatal(err)
	}
	conf := NewConfig(addr, "")
	conf.CertFile, conf.KeyFile = writeTestCert(t, t.TempDir())
	ctrl, err := NewFactory(b).Construct(t.Context(), conf, controller.ConstructOpts{Logger: le})
	if err != nil {
		t.Fatal(err)
	}

	// Run it until the test ends.
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = ctrl.Execute(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	// Complete a TLS handshake once the listener is up.
	deadline := time.Now().Add(20 * time.Second)
	for {
		conn, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true}) //nolint:gosec // self-signed test certificate
		if err == nil {
			conn.Close()
			return
		}
		if _, refused := err.(*net.OpError); !refused || time.Now().After(deadline) {
			t.Fatalf("tls handshake: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
