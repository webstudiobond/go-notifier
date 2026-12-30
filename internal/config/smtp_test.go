package config

import (
	"strconv"
	"strings"
	"testing"
)

func TestBuildSMTP_SupportedPorts(t *testing.T) {
	for _, port := range []int{25, 465, 587} {
		t.Run(strconv.Itoa(port), func(t *testing.T) {
			cfg, err := loadConfig(t, smtpDocument(accountJSON("mail.example.com", port, "noreply@example.com", "primary-secret-1")))
			if err != nil {
				t.Fatalf("LoadConfig unexpected error: %v", err)
			}
			assertEqual(t, "Port", cfg.SMTP.Primary.Port, port)
		})
	}
}

func TestBuildSMTP_UnsupportedPorts(t *testing.T) {
	for _, port := range []int{-1, 0, 24, 26, 2525, 590, 65536} {
		_, err := loadConfig(t, smtpDocument(accountJSON("relay.example.net", port, "noreply@example.net", "primary-secret-1")))
		want := "/smtp/primary/port: must be 25, 465, or 587"
		if err == nil || err.Error() != want {
			t.Errorf("port %d: expected %q, got %v", port, want, err)
		}
	}
}

func TestBuildSMTP_Hosts(t *testing.T) {
	tests := []struct {
		name       string
		host       string
		normalized string
		invalid    bool
	}{
		{host: "mail.example.com"},
		{host: " Mail.Example.COM ", normalized: "mail.example.com"},
		{host: "relay"},
		{host: "localhost"},
		{host: "127.0.0.1"},
		{host: "2001:db8::1"},
		{host: "smtp_a.example.com", invalid: true},
		{host: "smtp example.com", invalid: true},
		{host: "smtp.example.com:587", invalid: true},
		{host: "https://smtp.example.com", invalid: true},
		{host: "-smtp.example.com", invalid: true},
		{host: "smtp..example.com", invalid: true},
		{host: "example.123", invalid: true},
		{name: "empty host", host: "", invalid: true},
	}

	for _, tt := range tests {
		name := tt.name
		if name == "" {
			name = tt.host
		}
		t.Run(name, func(t *testing.T) {
			cfg, err := loadConfig(t, smtpDocument(accountJSON(tt.host, 465, "noreply@example.org", "primary-secret-1")))
			if tt.invalid {
				want := "/smtp/primary/host: must be a hostname or IP address"
				if err == nil || !strings.HasPrefix(err.Error(), want) {
					t.Fatalf("expected %q, got %v", want, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadConfig unexpected error: %v", err)
			}
			want := tt.host
			if tt.normalized != "" {
				want = tt.normalized
			}
			assertEqual(t, "Host", cfg.SMTP.Primary.Host, want)
		})
	}
}

func TestBuildSMTP_Mails(t *testing.T) {
	tests := []struct {
		name string
		mail string
		want string
	}{
		{name: "plain", mail: "billing@example.com", want: "billing@example.com"},
		{name: "outer spaces are trimmed", mail: " noreply@Sub.Example.COM ", want: "noreply@Sub.Example.COM"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := loadConfig(t, smtpDocument(accountJSON("mail.example.com", 587, tt.mail, "primary-secret-1")))
			if err != nil {
				t.Fatalf("LoadConfig unexpected error: %v", err)
			}
			assertEqual(t, "Mail", cfg.SMTP.Primary.Mail, tt.want)
		})
	}

	for _, tt := range invalidEmails {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadConfig(t, smtpDocument(accountJSON("mail.example.com", 587, tt.email, "primary-secret-1")))
			want := "/smtp/primary/mail: must be a bare email address"
			if err == nil || !strings.HasPrefix(err.Error(), want) {
				t.Fatalf("expected %q, got %v", want, err)
			}
		})
	}
}

func TestBuildSMTP_MissingSection(t *testing.T) {
	_, err := loadConfig(t, `{}`)
	want := "/smtp: missing required section"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}
}

func TestBuildSMTP_MissingAccount(t *testing.T) {
	_, err := loadConfig(t, `{"smtp":{}}`)
	want := "/smtp/primary: missing required account"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}
}

func TestBuildSMTP_AggregatesAccountErrors(t *testing.T) {
	_, err := loadConfig(t, smtpDocument(accountJSON("bad host", 2525, "not-an-address", "")))
	want := "/smtp/primary/host: must be a hostname or IP address\n" +
		"/smtp/primary/port: must be 25, 465, or 587\n" +
		"/smtp/primary/mail: must be a bare email address\n" +
		"/smtp/primary/password: must not be empty"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}
}

func TestBuildSMTP_Backup(t *testing.T) {
	tests := []struct {
		name    string
		backup  string
		wantErr string
	}{
		{name: "complete", backup: accountJSON("backup.example.net", 465, "noreply@example.net", "backup-secret-2")},
		{name: "empty object", backup: `{}`, wantErr: "/smtp/backup/host: missing required member"},
		{name: "partial", backup: `{"host":"backup.example.net"}`, wantErr: "/smtp/backup/port: missing required member"},
		{name: "unsupported port", backup: `{"host":"backup.example.net","port":2525,"mail":"noreply@example.net","password":"backup-secret-2"}`, wantErr: "/smtp/backup/port: must be 25, 465, or 587"},
		{name: "invalid host", backup: `{"host":"bad host","port":465,"mail":"noreply@example.net","password":"backup-secret-2"}`, wantErr: "/smtp/backup/host: must be a hostname or IP address"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := loadConfig(t, `{"smtp":{"primary":`+validAccountJSON+`,"backup":`+tt.backup+`}}`)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("expected %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadConfig unexpected error: %v", err)
			}
			if cfg.SMTP.Backup == nil || cfg.SMTP.Backup.Host != "backup.example.net" {
				t.Fatalf("expected the backup account, got %+v", cfg.SMTP.Backup)
			}
		})
	}
}
