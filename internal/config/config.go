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
	"github.com/snopan/qr/internal/tables"
)

type Config struct {
	POS    POS    `json:"pos"`
	Public Public `json:"public"`
	// TableKeyFile holds the hex key table QR codes are signed with.
	TableKeyFile string `json:"tableKeyFile"`
	// StripeFile holds Stripe's keys for takeaway orders, one KEY=value a
	// line with the names below, for when the environment cannot carry
	// them (launchd). Optional: without keys takeaway is off.
	StripeFile string `json:"stripeFile,omitempty"`
	// AlertsFile holds where to send alerts, NTFY_URL=… and optionally
	// NTFY_TOKEN=…, for when the environment cannot carry them. Optional:
	// without a URL there are no alerts.
	AlertsFile string       `json:"alertsFile,omitempty"`
	Limits     relay.Limits `json:"limits"`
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
	// AllowOrigins are the origins the customer page is served from, e.g.
	// "https://firsttaste.com.au". Browsers refuse the API's answers to any
	// other page.
	AllowOrigins []string `json:"allowOrigins"`
}

// Environment variables that, when set, hold the secrets in place of
// pos.secretFile and tableKeyFile, e.g. when the relay runs in a container
// and the platform injects them.
const (
	EnvPOSSecret = "QR_POS_SECRET"
	EnvTableKey  = "QR_TABLE_KEY"
)

// Stripe's keys, for takeaway orders paid online, come from the
// environment, or else from the file stripeFile names; never from
// relay.json itself. Without them takeaway is off.
const (
	EnvStripeSecretKey      = "STRIPE_SECRET_KEY"      // sk_live_… or sk_test_…
	EnvStripePublishableKey = "STRIPE_PUBLISHABLE_KEY" // pk_live_… or pk_test_…
	EnvStripeWebhookSecret  = "STRIPE_WEBHOOK_SECRET"  // whsec_…
)

// StripeKeys are Stripe's keys for takeaway orders.
type StripeKeys struct {
	Secret, Publishable, Webhook string
}

// StripeKeys returns the keys from the environment, each one missing there
// taken from StripeFile. ok is false unless all three are set, and err says
// if one looks wrong.
func (c Config) StripeKeys() (StripeKeys, bool, error) {
	file := map[string]string{}
	if c.StripeFile != "" {
		var err error
		if file, err = readEnvFile(c.StripeFile); err != nil {
			return StripeKeys{}, false, err
		}
	}
	get := func(name string) string {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v
		}
		return file[name]
	}
	return checkStripeKeys(StripeKeys{
		Secret:      get(EnvStripeSecretKey),
		Publishable: get(EnvStripePublishableKey),
		Webhook:     get(EnvStripeWebhookSecret),
	})
}

// readEnvFile reads KEY=value lines; blank lines and # comments are
// skipped. Error messages never quote a value.
func readEnvFile(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	vars := map[string]string{}
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("%s:%d: want NAME=value", path, i+1)
		}
		vars[strings.TrimSpace(name)] = strings.Trim(strings.TrimSpace(value), `"'`)
	}
	return vars, nil
}

func checkStripeKeys(k StripeKeys) (StripeKeys, bool, error) {
	if k.Secret == "" && k.Publishable == "" && k.Webhook == "" {
		return k, false, nil
	}
	switch {
	case !strings.HasPrefix(k.Secret, "sk_") && !strings.HasPrefix(k.Secret, "rk_"):
		return k, false, errors.New("config: $" + EnvStripeSecretKey + " must be a secret key (sk_…) or restricted key (rk_…)")
	case !strings.HasPrefix(k.Publishable, "pk_"):
		return k, false, errors.New("config: $" + EnvStripePublishableKey + " must be a publishable key (pk_…)")
	case !strings.HasPrefix(k.Webhook, "whsec_"):
		return k, false, errors.New("config: $" + EnvStripeWebhookSecret + " must be a webhook signing secret (whsec_…)")
	case strings.Contains(k.Secret, "_live_") != strings.Contains(k.Publishable, "_live_"):
		return k, false, errors.New("config: the Stripe secret and publishable keys must both be live keys, or both test keys")
	}
	return k, true, nil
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
	for _, p := range []*string{&cfg.POS.SecretFile, &cfg.TableKeyFile, &cfg.StripeFile, &cfg.AlertsFile} {
		if *p != "" && !filepath.IsAbs(*p) {
			*p = filepath.Join(dir, *p)
		}
	}
	switch {
	case cfg.POS.Listen == "" || cfg.Public.Listen == "":
		return cfg, errors.New("config: pos.listen and public.listen are required")
	case cfg.POS.SecretFile == "" && os.Getenv(EnvPOSSecret) == "":
		return cfg, errors.New("config: pos.secretFile or $" + EnvPOSSecret + " is required")
	case cfg.TableKeyFile == "" && os.Getenv(EnvTableKey) == "":
		return cfg, errors.New("config: tableKeyFile or $" + EnvTableKey + " is required")
	}
	return cfg, nil
}

// POSSecret returns $QR_POS_SECRET if it is set, else pos.secretFile's
// contents.
func (c Config) POSSecret() (string, error) {
	if v := os.Getenv(EnvPOSSecret); v != "" {
		return checkSecret(EnvPOSSecret, v)
	}
	return ReadSecret(c.POS.SecretFile)
}

// TableSigner returns the table signer from $QR_TABLE_KEY if it is set, else
// from tableKeyFile.
func (c Config) TableSigner() (*tables.Signer, error) {
	if v := os.Getenv(EnvTableKey); v != "" {
		s, err := tables.ParseSigner(v)
		if err != nil {
			return nil, fmt.Errorf("$%s: %w", EnvTableKey, err)
		}
		return s, nil
	}
	return tables.LoadSigner(c.TableKeyFile)
}

// ReadSecret reads a secret file, e.g. made with `openssl rand -hex 32`.
func ReadSecret(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return checkSecret(path, string(data))
}

func checkSecret(source, s string) (string, error) {
	s = strings.TrimSpace(s)
	if len(s) < 32 {
		return "", fmt.Errorf("%s: secret must be at least 32 characters", source)
	}
	return s, nil
}
