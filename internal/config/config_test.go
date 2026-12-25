package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStripeKeysFromFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "stripe.env")
	os.WriteFile(path, []byte("# test keys\nSTRIPE_SECRET_KEY=sk_test_a\nSTRIPE_PUBLISHABLE_KEY=\"pk_test_b\"\n\nSTRIPE_WEBHOOK_SECRET = whsec_c\n"), 0o600)
	for _, name := range []string{EnvStripeSecretKey, EnvStripePublishableKey, EnvStripeWebhookSecret} {
		t.Setenv(name, "")
	}
	keys, ok, err := Config{StripeFile: path}.StripeKeys()
	if err != nil || !ok || keys != (StripeKeys{"sk_test_a", "pk_test_b", "whsec_c"}) {
		t.Fatalf("got %+v %v %v", keys, ok, err)
	}
	// The environment wins over the file.
	t.Setenv(EnvStripeWebhookSecret, "whsec_env")
	if keys, _, _ := (Config{StripeFile: path}).StripeKeys(); keys.Webhook != "whsec_env" {
		t.Fatalf("webhook from %q", keys.Webhook)
	}
}

func TestStripeKeysChecks(t *testing.T) {
	cases := map[string]string{
		"none":           "",
		"mixed modes":    "STRIPE_SECRET_KEY=sk_live_a\nSTRIPE_PUBLISHABLE_KEY=pk_test_b\nSTRIPE_WEBHOOK_SECRET=whsec_c\n",
		"swapped":        "STRIPE_SECRET_KEY=pk_test_b\nSTRIPE_PUBLISHABLE_KEY=sk_test_a\nSTRIPE_WEBHOOK_SECRET=whsec_c\n",
		"no webhook":     "STRIPE_SECRET_KEY=sk_test_a\nSTRIPE_PUBLISHABLE_KEY=pk_test_b\n",
		"not name=value": "STRIPE_SECRET_KEY sk_test_a\n",
	}
	for name, file := range cases {
		t.Run(name, func(t *testing.T) {
			for _, env := range []string{EnvStripeSecretKey, EnvStripePublishableKey, EnvStripeWebhookSecret} {
				t.Setenv(env, "")
			}
			path := filepath.Join(t.TempDir(), "stripe.env")
			os.WriteFile(path, []byte(file), 0o600)
			_, ok, err := Config{StripeFile: path}.StripeKeys()
			if ok || (name == "none") != (err == nil) {
				t.Fatalf("ok %v, err %v", ok, err)
			}
		})
	}
}
