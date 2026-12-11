// Package redisconn owns how xtralink connects to Redis/Valkey: the
// `settings.redis` block, the client built from it, and the checks that
// tell whether that client can do what the job queue and the workflow lock
// need (s. Check).
package redisconn

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/redis/go-redis/v9"
)

// Config is the `settings.redis` block. More than one node, or ClusterMode,
// switches to cluster mode.
type Config struct {
	Nodes []string `yaml:"nodes"`
	// ClusterMode is for a cluster reached through a single address, such
	// as a Kubernetes service.
	ClusterMode bool       `yaml:"clusterMode,omitempty"`
	User        string     `yaml:"user,omitempty"`
	Password    string     `yaml:"password,omitempty"`
	DB          int        `yaml:"db,omitempty"`
	TLS         *TLSConfig `yaml:"tls,omitempty"`

	tlsConfig *tls.Config
}

// TLSConfig turns TLS on by being present, even empty: then the server is
// verified against the system roots.
type TLSConfig struct {
	// CA is a PEM file of the certificates the server's is verified
	// against, instead of the system roots.
	CA string `yaml:"ca,omitempty"`
	// Cert and Key are the PEM files of a client certificate, for servers
	// that require one.
	Cert               string `yaml:"cert,omitempty"`
	Key                string `yaml:"key,omitempty"`
	ServerName         string `yaml:"serverName,omitempty"`
	InsecureSkipVerify bool   `yaml:"insecureSkipVerify,omitempty"`
}

func (c Config) IsConfigured() bool { return len(c.Nodes) > 0 }

func (c Config) IsCluster() bool { return len(c.Nodes) > 1 || c.ClusterMode }

// Normalize trims and checks the block and loads the TLS files, so that a
// missing or broken certificate fails loading the config rather than the
// first command. label is how errors name the block.
func (c *Config) Normalize(label string) error {
	for i, node := range c.Nodes {
		c.Nodes[i] = strings.TrimSpace(node)
		if c.Nodes[i] == "" {
			return fmt.Errorf("%s.nodes[%d] is empty", label, i)
		}
	}
	c.User = strings.TrimSpace(c.User)

	if !c.IsConfigured() {
		if c.User != "" || c.Password != "" || c.DB != 0 || c.TLS != nil || c.ClusterMode {
			return fmt.Errorf("%s: clusterMode, user, password, db and tls need at least one entry in nodes", label)
		}
		return nil
	}
	if c.DB < 0 {
		return fmt.Errorf("%s.db must be >= 0, got %d", label, c.DB)
	}
	if c.DB != 0 && c.IsCluster() {
		return fmt.Errorf("%s.db: a cluster only has db 0", label)
	}
	// Redis only sends a user along with a password; with certificate auth
	// the server takes the user from the certificate instead.
	if c.User != "" && c.Password == "" {
		return fmt.Errorf("%s.user without password would be ignored; for certificate auth leave user out, the server takes it from the certificate", label)
	}

	if c.TLS != nil {
		tlsConfig, err := c.TLS.load()
		if err != nil {
			return fmt.Errorf("%s.tls: %w", label, err)
		}
		c.tlsConfig = tlsConfig
	}
	return nil
}

func (t *TLSConfig) load() (*tls.Config, error) {
	t.CA = strings.TrimSpace(t.CA)
	t.Cert = strings.TrimSpace(t.Cert)
	t.Key = strings.TrimSpace(t.Key)
	t.ServerName = strings.TrimSpace(t.ServerName)

	config := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		ServerName:         t.ServerName,
		InsecureSkipVerify: t.InsecureSkipVerify,
	}

	if t.CA != "" {
		pem, err := os.ReadFile(t.CA)
		if err != nil {
			return nil, fmt.Errorf("ca: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("ca: %s holds no PEM certificate", t.CA)
		}
		config.RootCAs = pool
	}

	if (t.Cert == "") != (t.Key == "") {
		return nil, errors.New("cert and key must be set together")
	}
	if t.Cert != "" {
		pair, err := tls.LoadX509KeyPair(t.Cert, t.Key)
		if err != nil {
			return nil, fmt.Errorf("cert/key: %w", err)
		}
		config.Certificates = []tls.Certificate{pair}
	}
	return config, nil
}

// Options must only be called on a Config that went through Normalize.
func (c Config) Options() *redis.UniversalOptions {
	return &redis.UniversalOptions{
		Addrs:         c.Nodes,
		IsClusterMode: c.ClusterMode,
		Username:      c.User,
		Password:      c.Password,
		DB:            c.DB,
		TLSConfig:     c.tlsConfig,
	}
}

// NewClient connects lazily: go-redis dials on the first command, so
// building a client never blocks or fails because Redis is down.
func (c Config) NewClient() redis.UniversalClient {
	return redis.NewUniversalClient(c.Options())
}
