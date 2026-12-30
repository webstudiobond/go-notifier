package config

import (
	"encoding/json/jsontext"
	"errors"
	"net"
	"strings"
)

// SMTPAccountConfig holds the credentials and transport settings of one SMTP relay account.
type SMTPAccountConfig struct {
	Host     string
	Mail     string
	Password string
	FromName string
	Port     int
}

// SMTPConfig pairs the mandatory primary relay with the optional backup relay used for failover.
type SMTPConfig struct {
	Backup  *SMTPAccountConfig
	Primary SMTPAccountConfig
}

func buildSMTP(raw *rawSMTP, fromName string) (SMTPConfig, error) {
	if raw == nil {
		return SMTPConfig{}, invalidAt(smtpPath, "missing required section")
	}
	errs := make([]error, 0, 2)
	primary, primaryErr := buildAccount(raw.Primary, smtpPath.AppendToken("primary"), fromName)
	errs = append(errs, primaryErr)
	cfg := SMTPConfig{Primary: primary}
	if raw.Backup != nil {
		backup, backupErr := buildAccount(raw.Backup, smtpPath.AppendToken("backup"), fromName)
		if backupErr == nil {
			cfg.Backup = &backup
		}
		errs = append(errs, backupErr)
	}
	return cfg, errors.Join(errs...)
}

func buildAccount(raw *rawAccount, path jsontext.Pointer, fromName string) (SMTPAccountConfig, error) {
	if raw == nil {
		return SMTPAccountConfig{}, invalidAt(path, "missing required account")
	}
	account := SMTPAccountConfig{Password: raw.Password, FromName: fromName, Port: raw.Port}
	errs := make([]error, 0, 4)
	if host, ok := validateHost(raw.Host); ok {
		account.Host = host
	} else {
		errs = append(errs, invalidAt(path.AppendToken("host"), "must be a hostname or IP address"))
	}
	if !isSupportedSMTPPort(raw.Port) {
		errs = append(errs, invalidAt(path.AppendToken("port"), "must be 25, 465, or 587"))
	}
	if address, ok := parseBareEmail(raw.Mail); ok {
		account.Mail = address
	} else {
		errs = append(errs, invalidAt(path.AppendToken("mail"), "must be a bare email address"))
	}
	if raw.Password == "" {
		errs = append(errs, invalidAt(path.AppendToken("password"), "must not be empty"))
	}
	return account, errors.Join(errs...)
}

func isSupportedSMTPPort(port int) bool {
	return port == 25 || port == 465 || port == 587
}

func validateHost(host string) (string, bool) {
	clean := strings.ToLower(strings.TrimSpace(host))
	if clean == "" {
		return "", false
	}
	if net.ParseIP(clean) != nil {
		return clean, true
	}
	return clean, validateDomain(clean) == nil
}
