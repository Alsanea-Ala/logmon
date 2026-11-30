package agent

import (
	"strings"
	"testing"
	"time"
)

// validAudit2Config mirrors TestConfigValidate's builder so this file does
// not depend on edits to config_test.go.
func validAudit2Config() Config {
	return Config{
		ID:         "prod-1",
		Hostname:   "api-01",
		Server:     "logs:9000",
		Token:      strings.Repeat("a", 32),
		RetryDelay: time.Second,
		Sources:    []Source{{Type: "file", Path: "app.log", App: "app", Category: "access"}},
	}
}

// TestConfigValidateRejectsControlCharacters is the agent-side half of the
// server's category/hostname control-character fix: validating locally must
// catch what the server would otherwise NACK (category) or refuse at
// connect time (hostname), since a NACK turns into errRejected and the
// agent exits.
func TestConfigValidateRejectsControlCharacters(t *testing.T) {
	invalidUTF8 := string([]byte{0xff, 0xfe})

	t.Run("hostname", func(t *testing.T) {
		tests := []struct {
			name     string
			hostname string
			wantErr  bool
		}{
			{"ANSI escape", "api\x1b[31m-01", true},
			{"C1 control", "api\u009b-01", true},
			{"DEL", "api\x7f-01", true},
			{"embedded tab", "api\t01", true},
			{"invalid UTF-8", invalidUTF8, true},
			{"non-ASCII letters", "café", false},
		}
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				cfg := validAudit2Config()
				cfg.Hostname = test.hostname
				err := cfg.Validate()
				if test.wantErr && err == nil {
					t.Fatalf("hostname %q: expected validation error", test.hostname)
				}
				if !test.wantErr && err != nil {
					t.Fatalf("hostname %q: unexpected error: %v", test.hostname, err)
				}
			})
		}
	})

	t.Run("category", func(t *testing.T) {
		tests := []struct {
			name     string
			category string
			wantErr  bool
		}{
			{"ANSI escape", "\x1b[31m", true},
			{"C1 control", "\u009b", true},
			{"DEL", "\x7f", true},
			{"embedded tab", "tab\there", true},
			{"invalid UTF-8", invalidUTF8, true},
			{"non-ASCII letters", "café", false},
		}
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				cfg := validAudit2Config()
				cfg.Sources[0].Category = test.category
				err := cfg.Validate()
				if test.wantErr && err == nil {
					t.Fatalf("category %q: expected validation error", test.category)
				}
				if !test.wantErr && err != nil {
					t.Fatalf("category %q: unexpected error: %v", test.category, err)
				}
			})
		}
	})
}
