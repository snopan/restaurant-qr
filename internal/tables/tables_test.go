package tables

import "testing"

func TestTokenRoundTrip(t *testing.T) {
	s, _ := NewSigner([]byte("0123456789abcdef0123456789abcdef"))
	for _, table := range []string{"A1", "B12", "a.b"} {
		got, ok := s.Verify(s.Token(table))
		if !ok || got != table {
			t.Errorf("Verify(Token(%q)) = %q, %v", table, got, ok)
		}
	}
}

func TestVerifyRejects(t *testing.T) {
	s, _ := NewSigner([]byte("0123456789abcdef0123456789abcdef"))
	other, _ := NewSigner([]byte("fedcba9876543210fedcba9876543210"))
	a1 := s.Token("A1")
	sig := a1[len("A1"):]
	for name, token := range map[string]string{
		"empty":         "",
		"no signature":  "A1",
		"no table":      sig,
		"other table":   "A2" + sig,
		"other key":     other.Token("A1"),
		"bad base64":    "A1.!!!",
		"truncated sig": a1[:len(a1)-2],
	} {
		if table, ok := s.Verify(token); ok {
			t.Errorf("%s: Verify(%q) accepted, table %q", name, token, table)
		}
	}
}

func TestShortKey(t *testing.T) {
	if _, err := NewSigner([]byte("short")); err == nil {
		t.Error("NewSigner accepted a 5-byte key")
	}
}
