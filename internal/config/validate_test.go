package config

import (
	"strings"
	"testing"
)

func TestParseBareEmail(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "plain", raw: "team@example.org", want: "team@example.org"},
		{name: "outer whitespace is trimmed", raw: "  orders@example.net\t", want: "orders@example.net"},
		{name: "plus tag", raw: "alerts+wiki@sub.example.org", want: "alerts+wiki@sub.example.org"},
		{name: "uppercase is preserved", raw: "Admin@Example.com", want: "Admin@Example.com"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseBareEmail(tt.raw)
			if !ok || got != tt.want {
				t.Fatalf("parseBareEmail(%q) = %q, %v; want %q", tt.raw, got, ok, tt.want)
			}
		})
	}

	for _, tt := range invalidEmails {
		t.Run(tt.name, func(t *testing.T) {
			if got, ok := parseBareEmail(tt.email); ok {
				t.Fatalf("parseBareEmail(%q) = %q, true; want rejection", tt.email, got)
			}
		})
	}

	if got, ok := parseBareEmail("sales\x00@example.com"); ok {
		t.Fatalf("parseBareEmail with a nul byte = %q, true; want rejection", got)
	}
}

func TestValidateDomain(t *testing.T) {
	tests := []struct {
		name   string
		domain string
		want   bool
	}{
		{name: "local hostname", domain: "localhost", want: true},
		{name: "trailing dot", domain: "valid.example.com.", want: true},
		{name: "single label", domain: "relay", want: true},
		{name: "uppercase is normalized", domain: "API.Example.COM", want: true},
		{name: "absent domain", domain: ""},
		{name: "too long", domain: strings.Repeat("a.", 130) + "com"},
		{name: "numeric tld", domain: "server.123"},
		{name: "numeric tld with subdomain", domain: "api.sub.456"},
		{name: "underscore", domain: "mail_relay.example.com"},
		{name: "space", domain: "mail relay.example.com"},
		{name: "leading hyphen label", domain: "-mail.example.com"},
		{name: "label too long", domain: strings.Repeat("a", 64) + ".example.com"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := validateDomain(tt.domain); (err == nil) != tt.want {
				t.Fatalf("validateDomain(%q) error = %v, want valid = %v", tt.domain, err, tt.want)
			}
		})
	}
}

func TestValidateServerName(t *testing.T) {
	tests := []struct {
		name   string
		server string
		want   bool
	}{
		{name: "domain only", server: "api.example.org", want: true},
		{name: "domain with port", server: "mail.example.net:587", want: true},
		{name: "ipv4 with port", server: "192.0.2.1:8080", want: true},
		{name: "ipv6 with port", server: "[2001:db8::1]:8448", want: true},
		{name: "port zero", server: "mail.example.org:0"},
		{name: "port too high", server: "mail.example.org:65536"},
		{name: "port not numeric", server: "mail.example.org:portnum"},
		{name: "underscore host", server: "mail_relay.example.org:587"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := validateServerName(tt.server); (err == nil) != tt.want {
				t.Fatalf("validateServerName(%q) error = %v, want valid = %v", tt.server, err, tt.want)
			}
		})
	}
}
