package ingest

import "testing"

func TestRedactorBuiltinPatterns(t *testing.T) {
	r := NewRedactor(nil)
	tests := []struct {
		name string
		in   string
		want string
	}{
		// API keys: sk-/pk-/rk- prefixed.
		{"openai style key", "key sk-1234567890abcdefghijklmnop leaked", "key [redacted] leaked"},
		{"pk key", "pk-live-abcdefghijklmnopqrstuv", "[redacted]"},
		{"rk key", "rk-test-abcdefghijklmnopqrstuv", "[redacted]"},

		// GitHub, GitHub fine-grained, GitLab, Slack.
		{"github token", "ghp_abcdefghijklmnopqrstuvwxyz0123456789", "[redacted]"},
		{"github fine grained pat", "github_pat_11ABCDEFG0123456789_abcdefghijklmnopqrstuvwxyz", "[redacted]"},
		{"gitlab token", "glpat-abcdefghijklmnopqrst", "[redacted]"},
		{"slack token", "xoxb-1234567890-abcdefghij", "[redacted]"},

		// Cloud provider keys.
		{"aws access key", "AKIAIOSFODNN7EXAMPLE", "[redacted]"},
		{"google api key", "AIzaSyA1234567890abcdefghijklmnopqrstuv", "[redacted]"},

		// Authorization headers.
		{"bearer token", "Authorization: Bearer abcdefghijklmnopqrstuvwxyz012345", "Authorization: [redacted]"},

		// Private key blocks, including embedded newlines.
		{"rsa private key", "-----BEGIN RSA PRIVATE KEY-----\nMIIBVAIBADANBgkqhkiG9w0BAQEFAASCAT4wggE6\n-----END RSA PRIVATE KEY-----", "[redacted]"},
		{"openssh private key", "-----BEGIN OPENSSH PRIVATE KEY-----\nbm90LWEtcmVhbC1rZXk=\n-----END OPENSSH PRIVATE KEY-----", "[redacted]"},

		// key=value / key: value secrets keep the label and separator.
		{"password assignment", "password=hunter2hunter2", "password=[redacted]"},
		{"token assignment", "token: abcdefgh12345678", "token: [redacted]"},
		{"quoted api key", `API_KEY: "abcdef123456"`, `API_KEY: "[redacted]"`},
		{"passwd assignment", "passwd = s3cr3tvalue", "passwd = [redacted]"},

		// Ordinary prose and look-alikes must survive untouched.
		{"plain prose", "The parser skipped a line and retried later.", "The parser skipped a line and retried later."},
		{"risk based", "We took a risk-based approach to password management.", "We took a risk-based approach to password management."},
		{"bearer of news", "The bearer of bad news walked in.", "The bearer of bad news walked in."},
		{"short sk prefix", "The sk- prefix alone is not a key.", "The sk- prefix alone is not a key."},
		{"aws prefix only", "AKIA is just a prefix, not a key.", "AKIA is just a prefix, not a key."},
		{"public key block", "-----BEGIN PUBLIC KEY-----\nMIIBIjANBgkq\n-----END PUBLIC KEY-----", "-----BEGIN PUBLIC KEY-----\nMIIBIjANBgkq\n-----END PUBLIC KEY-----"},
		{"password without value", "Use a strong password: at least twelve characters.", "Use a strong password: at least twelve characters."},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := r.Apply(tt.in); got != tt.want {
				t.Errorf("Apply(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestRedactorExtraPatterns(t *testing.T) {
	r := NewRedactor([]string{`(?i)internal-token-[a-z0-9]+`})
	if got, want := r.Apply("internal-token-abc123 and sk-1234567890abcdefghijklmnop"), "[redacted] and [redacted]"; got != want {
		t.Errorf("Apply() = %q, want %q", got, want)
	}
}

func TestRedactorEmpty(t *testing.T) {
	if got := NewRedactor(nil).Apply(""); got != "" {
		t.Errorf("Apply(\"\") = %q, want empty", got)
	}
	var nilRedactor *Redactor
	if got := nilRedactor.Apply("sk-1234567890abcdefghijklmnop"); got != "sk-1234567890abcdefghijklmnop" {
		t.Errorf("nil Redactor changed input: %q", got)
	}
}
