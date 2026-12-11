package redisconn

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNormalize_Rules(t *testing.T) {
	cases := map[string]struct {
		config  Config
		wantErr string
	}{
		"nothing configured":    {config: Config{}},
		"single node":           {config: Config{Nodes: []string{" localhost:6379 "}}},
		"empty node":            {config: Config{Nodes: []string{""}}, wantErr: "nodes[0] is empty"},
		"auth without nodes":    {config: Config{Password: "x"}, wantErr: "need at least one entry in nodes"},
		"user without password": {config: Config{Nodes: []string{"a:1"}, User: "u"}, wantErr: "user without password would be ignored"},
		"password alone":        {config: Config{Nodes: []string{"a:1"}, Password: "p"}},
		"db on a single node":   {config: Config{Nodes: []string{"a:1"}, DB: 3}},
		"clusterMode alone":     {config: Config{ClusterMode: true}, wantErr: "need at least one entry in nodes"},
		"db in clusterMode":     {config: Config{Nodes: []string{"a:1"}, ClusterMode: true, DB: 3}, wantErr: "only has db 0"},
		"db in a cluster":       {config: Config{Nodes: []string{"a:1", "b:1"}, DB: 3}, wantErr: "only has db 0"},
		"negative db":           {config: Config{Nodes: []string{"a:1"}, DB: -1}, wantErr: "must be >= 0"},
		"empty tls block":       {config: Config{Nodes: []string{"a:1"}, TLS: &TLSConfig{}}},
		"cert without key":      {config: Config{Nodes: []string{"a:1"}, TLS: &TLSConfig{Cert: "c.pem"}}, wantErr: "cert and key must be set together"},
		"missing ca file":       {config: Config{Nodes: []string{"a:1"}, TLS: &TLSConfig{CA: "/does/not/exist.pem"}}, wantErr: "ca:"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			err := c.config.Normalize("settings.redis")
			switch {
			case c.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
				t.Fatalf("error = %v, want one containing %q", err, c.wantErr)
			}
		})
	}
}

func TestNormalize_LoadsTLSFiles(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := writeSelfSigned(t, dir, "a")

	config := Config{Nodes: []string{"a:1"}, TLS: &TLSConfig{CA: certFile, Cert: certFile, Key: keyFile, ServerName: "redis.internal"}}
	if err := config.Normalize("settings.redis"); err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	tlsConfig := config.Options().TLSConfig
	if tlsConfig == nil || tlsConfig.RootCAs == nil || len(tlsConfig.Certificates) != 1 || tlsConfig.ServerName != "redis.internal" {
		t.Fatalf("TLSConfig = %+v", tlsConfig)
	}
}

func TestNormalize_RefusesMismatchedCertAndKey(t *testing.T) {
	dir := t.TempDir()
	certFile, _ := writeSelfSigned(t, dir, "a")
	_, otherKey := writeSelfSigned(t, dir, "b")

	config := Config{Nodes: []string{"a:1"}, TLS: &TLSConfig{Cert: certFile, Key: otherKey}}
	if err := config.Normalize("settings.redis"); err == nil || !strings.Contains(err.Error(), "cert/key") {
		t.Fatalf("error = %v, want a cert/key mismatch", err)
	}
}

func TestOptions_WithoutTLSHasNoTLSConfig(t *testing.T) {
	config := Config{Nodes: []string{"a:1"}, User: "u", Password: "p"}
	if err := config.Normalize("settings.redis"); err != nil {
		t.Fatal(err)
	}
	options := config.Options()
	if options.TLSConfig != nil || options.Username != "u" || options.Password != "p" {
		t.Fatalf("Options = %+v", options)
	}
}

func writeSelfSigned(t *testing.T, dir, name string) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile = filepath.Join(dir, name+".crt")
	keyFile = filepath.Join(dir, name+".key")
	writePEM(t, certFile, "CERTIFICATE", der)
	writePEM(t, keyFile, "EC PRIVATE KEY", keyDER)
	return certFile, keyFile
}

func writePEM(t *testing.T, path, blockType string, der []byte) {
	t.Helper()
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}
