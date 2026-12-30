package config

import (
	"encoding/json/jsontext"
	"errors"
	"net"
	"net/mail"
	"strconv"
	"strings"
)

const (
	maxEmailLength     = 254
	maxLocalPartLength = 64

	documentRoot = jsontext.Pointer("")
	smtpPath     = jsontext.Pointer("/smtp")
	channelsPath = jsontext.Pointer("/channels")
	routingPath  = jsontext.Pointer("/routing")
)

type configError struct {
	location string
	reason   string
}

func (e *configError) Error() string {
	return e.location + ": " + e.reason
}

type unknownMemberError struct {
	path jsontext.Pointer
}

func (e *unknownMemberError) Error() string {
	return pointerString(e.path) + ": unknown object member"
}

func invalidAt(path jsontext.Pointer, reason string) error {
	return &configError{location: pointerString(path), reason: reason}
}

func unknownMemberAt(path jsontext.Pointer) error {
	return &unknownMemberError{path: path}
}

func pointerString(path jsontext.Pointer) string {
	if path == "" {
		return "(root)"
	}
	return string(path)
}

func parseBareEmail(raw string) (string, bool) {
	address := strings.TrimSpace(raw)
	if address == "" || len(address) > maxEmailLength || strings.IndexFunc(address, isASCIIControl) >= 0 {
		return "", false
	}
	parsed, err := mail.ParseAddress(address)
	if err != nil || parsed.Name != "" || parsed.Address != address {
		return "", false
	}
	localEnd := strings.LastIndex(address, "@")
	if localEnd < 0 || localEnd > maxLocalPartLength {
		return "", false
	}
	return address, true
}

func isASCIIControl(r rune) bool {
	return r < 0x20 || r == 0x7f
}

func validateDomainLabel(part string) error {
	pl := len(part)
	if pl < 1 || pl > 63 {
		return errors.New("domain label length must be between 1 and 63")
	}
	if part[0] == '-' || part[pl-1] == '-' {
		return errors.New("domain label cannot start or end with hyphen")
	}
	for i := range len(part) {
		c := part[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return errors.New("invalid character in domain label")
		}
	}
	return nil
}

func isNumericLabel(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func validateDomain(domain string) error {
	domain = strings.TrimSpace(strings.ToLower(domain))
	if domain == "localhost" {
		return nil
	}
	domain = strings.TrimSuffix(domain, ".")
	if len(domain) < 1 || len(domain) > 253 {
		return errors.New("domain length must be between 1 and 253")
	}
	parts := strings.Split(domain, ".")
	for _, part := range parts {
		if err := validateDomainLabel(part); err != nil {
			return err
		}
	}
	if len(parts) >= 2 && isNumericLabel(parts[len(parts)-1]) {
		return errors.New("top-level domain cannot be purely numeric")
	}
	return nil
}

func validateServerName(name string) error {
	host, portStr, err := net.SplitHostPort(name)
	if err != nil {
		host = name
	} else {
		port, portErr := strconv.Atoi(portStr)
		if portErr != nil || port < 1 || port > 65535 {
			return errors.New("port must be between 1 and 65535")
		}
	}

	cleanHost := strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	if net.ParseIP(cleanHost) != nil {
		return nil
	}

	return validateDomain(cleanHost)
}
