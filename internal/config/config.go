// Package config loads relay.json.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/snopan/qr/internal/relay"
)

type Config struct {
	POS    POS    `json:"pos"`
	Public Public `json:"public"`
	// TableKeyFile holds the hex key table QR codes are signed with.
	TableKeyFile string `json:"tableKeyFile"`
	// Web is a folder to serve the customer page from instead of the one
	// built into the relay, e.g. "web" while working on it.
	Web    string       `json:"web"`
	Limits relay.Limits `json:"limits"`
}

// POS is the listener the POS connects to. Listen must be the box's
// tailnet address (100.x.y.z:port), never all interfaces.
type POS struct {
	Listen     string `json:"listen"`
	SecretFile string `json:"secretFile"`
}

// Public is the listener customers reach, usually behind a TLS proxy.
type Public struct {
	Listen string `json:"listen"`
	// ClientIPHeader names the header the proxy puts the customer's address
	// in, e.g. "X-Forwarded-For".
	ClientIPHeader string `json:"clientIPHeader"`
}

// Load reads path. Relative file names in it are taken from path's folder.
// Limits left out keep their defaults.
func Load(path string) (Config, error) {
	cfg := Config{Limits: relay.DefaultLimits()}
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("%s: %w", path, err)
	}
	dir := filepath.Dir(path)
	for _, p := range []*string{&cfg.POS.SecretFile, &cfg.TableKeyFile, &cfg.Web} {
		if *p != "" && !filepath.IsAbs(*p) {
			*p = filepath.Join(dir, *p)
		}
	}
	switch {
	case cfg.POS.Listen == "" || cfg.Public.Listen == "":
		return cfg, errors.New("config: pos.listen and public.listen are required")
	case cfg.POS.SecretFile == "" || cfg.TableKeyFile == "":
		return cfg, errors.New("config: pos.secretFile and tableKeyFile are required")
	}
	return cfg, nil
}

// ReadSecret reads a secret file, e.g. made with `openssl rand -hex 32`.
func ReadSecret(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(data))
	if len(s) < 32 {
		return "", fmt.Errorf("%s: secret must be at least 32 characters", path)
	}
	return s, nil
}
