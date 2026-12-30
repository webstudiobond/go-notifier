package sender

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"github.com/webstudiobond/go-notifier/internal/config"
)

const (
	defaultSMTPDialTimeout        = 5 * time.Second
	defaultSMTPTransactionTimeout = 30 * time.Second
	defaultSMTPQuitTimeout        = time.Second
)

var errEmptyRecipients = errors.New("cannot deliver mail: recipient list is empty")

type contextDialer interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

func defaultDialer() contextDialer {
	return &net.Dialer{Timeout: defaultSMTPDialTimeout}
}

func applyConnDeadline(conn net.Conn, deadline time.Time) {
	if err := conn.SetDeadline(deadline); err != nil {
		slog.Debug("smtp connection deadline update failed", "error", err)
	}
}

func bindConnContext(ctx context.Context, conn net.Conn) func() bool {
	if deadline, ok := ctx.Deadline(); ok {
		applyConnDeadline(conn, deadline)
	} else {
		applyConnDeadline(conn, time.Now().Add(defaultSMTPTransactionTimeout))
	}
	return context.AfterFunc(ctx, func() {
		applyConnDeadline(conn, time.Now())
	})
}

func closeSMTPClient(ctx context.Context, conn net.Conn, client *smtp.Client, sendQuit bool) {
	if sendQuit && ctx.Err() == nil {
		quitDeadline := time.Now().Add(defaultSMTPQuitTimeout)
		if deadline, ok := ctx.Deadline(); ok && deadline.Before(quitDeadline) {
			quitDeadline = deadline
		}
		applyConnDeadline(conn, quitDeadline)
		if err := client.Quit(); err == nil {
			return
		}
	}
	if closeErr := client.Close(); closeErr != nil {
		slog.Debug("smtp client close failed", "error", closeErr)
	}
}

func defaultSMTPDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	dialer := newDialer()
	conn, err := dialer.DialContext(ctx, network, addr)
	if err != nil {
		return nil, fmt.Errorf("dial: %w", err)
	}
	return conn, nil
}

func defaultTLSConfig(serverName string) *tls.Config {
	return &tls.Config{
		ServerName: serverName,
		MinVersion: tls.VersionTLS12,
	}
}

func defaultSMTPClientData(client *smtp.Client) (io.WriteCloser, error) {
	w, err := client.Data()
	if err != nil {
		return nil, fmt.Errorf("client data: %w", err)
	}
	return w, nil
}

func defaultNewQuotedPrintableWriter(w io.Writer) io.WriteCloser {
	return quotedprintable.NewWriter(w)
}

var (
	newDialer                = defaultDialer
	smtpDialContext          = defaultSMTPDialContext
	newTLSConfig             = defaultTLSConfig
	smtpNewClient            = smtp.NewClient
	smtpClientData           = defaultSMTPClientData
	newQuotedPrintableWriter = defaultNewQuotedPrintableWriter
)

// SMTPSender implements authenticated SMTP relay delivery over TLS.
type SMTPSender struct {
	siteName string
	cfg      config.SMTPAccountConfig
}

// NewSMTPSender creates an initialized SMTPSender driver.
func NewSMTPSender(cfg *config.SMTPAccountConfig, siteName string) *SMTPSender {
	var account config.SMTPAccountConfig
	if cfg != nil {
		account = *cfg
	}
	return &SMTPSender{
		siteName: siteName,
		cfg:      account,
	}
}

// Name returns the driver identifier.
func (s *SMTPSender) Name() string {
	return smtpSenderName
}

// Send builds standard MIME messages with optional attachments and delivers them to the SMTP server.
func (s *SMTPSender) Send(ctx context.Context, msg *Message, _ bool) error {
	recipients := msg.UniqueRecipients()
	if len(recipients) == 0 {
		return errEmptyRecipients
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("smtp send cancelled: %w", err)
	}

	slog.Debug(
		"dispatching smtp message",
		"host", s.cfg.Host,
		"port", s.cfg.Port,
		"to_count", len(msg.To),
		"cc_count", len(msg.CC),
		"bcc_count", len(msg.BCC),
		"rcpt_count", len(recipients),
		"recipients", recipients,
		"subject", msg.Subject,
	)

	rawMail := s.buildMIMEMessage(msg)
	addr := net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port))

	if s.cfg.Port == 465 {
		return s.sendImplicitTLS(ctx, addr, rawMail, recipients)
	}
	return s.sendStartTLS(ctx, addr, rawMail, recipients)
}

func (s *SMTPSender) sendImplicitTLS(ctx context.Context, addr string, data []byte, recipients []string) error {
	tlsConfig := newTLSConfig(s.cfg.Host)

	rawConn, err := smtpDialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("dial smtp tls: %w", err)
	}
	stopDeadline := bindConnContext(ctx, rawConn)
	defer stopDeadline()

	tlsConn := tls.Client(rawConn, tlsConfig)
	if err = tlsConn.HandshakeContext(ctx); err != nil {
		if closeErr := rawConn.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			return fmt.Errorf("%w: close raw connection: %w", err, closeErr)
		}
		return fmt.Errorf("smtp tls handshake: %w", err)
	}

	client, err := smtpNewClient(tlsConn, s.cfg.Host)
	if err != nil {
		if closeErr := tlsConn.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			return fmt.Errorf("%w: close tls connection: %w", err, closeErr)
		}
		return fmt.Errorf("init smtp client: %w", err)
	}

	txErr := s.executeSMTPTransaction(ctx, client, data, recipients)
	closeSMTPClient(ctx, rawConn, client, txErr == nil)
	return txErr
}

func (s *SMTPSender) sendStartTLS(ctx context.Context, addr string, data []byte, recipients []string) error {
	conn, err := smtpDialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("dial smtp: %w", err)
	}
	stopDeadline := bindConnContext(ctx, conn)
	defer stopDeadline()

	client, err := smtpNewClient(conn, s.cfg.Host)
	if err != nil {
		if closeErr := conn.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			return fmt.Errorf("%w: close connection: %w", err, closeErr)
		}
		return fmt.Errorf("init smtp client: %w", err)
	}

	if ok, _ := client.Extension("STARTTLS"); ok {
		tlsConfig := newTLSConfig(s.cfg.Host)
		if err = client.StartTLS(tlsConfig); err != nil {
			closeSMTPClient(ctx, conn, client, false)
			return fmt.Errorf("smtp starttls: %w", err)
		}
	}

	txErr := s.executeSMTPTransaction(ctx, client, data, recipients)
	closeSMTPClient(ctx, conn, client, txErr == nil)
	return txErr
}

func (s *SMTPSender) executeSMTPTransaction(ctx context.Context, client *smtp.Client, data []byte, recipients []string) error {
	select {
	case <-ctx.Done():
		return fmt.Errorf("smtp transaction cancelled: %w", ctx.Err())
	default:
	}

	auth := smtp.PlainAuth("", s.cfg.Mail, s.cfg.Password, s.cfg.Host)
	if err := client.Auth(auth); err != nil {
		return fmt.Errorf("smtp authentication failed: %w", err)
	}

	if err := client.Mail(s.cfg.Mail); err != nil {
		return fmt.Errorf("smtp mail from failed: %w", err)
	}

	for _, rcpt := range recipients {
		if err := client.Rcpt(rcpt); err != nil {
			return fmt.Errorf("smtp rcpt to failed: %w", err)
		}
	}

	w, err := smtpClientData(client)
	if err != nil {
		return fmt.Errorf("smtp data command failed: %w", err)
	}

	if _, err = w.Write(data); err != nil {
		if closeErr := w.Close(); closeErr != nil {
			return fmt.Errorf("%w: close data writer: %w", err, closeErr)
		}
		return fmt.Errorf("smtp write message data failed: %w", err)
	}

	if err = w.Close(); err != nil {
		return fmt.Errorf("smtp close data writer failed: %w", err)
	}

	return nil
}

func extractDomain(addr, fallback string) string {
	parsed, err := mail.ParseAddress(addr)
	target := addr
	if err == nil {
		target = parsed.Address
	}
	if atIdx := strings.LastIndex(target, "@"); atIdx != -1 && atIdx+1 < len(target) {
		domain := strings.Trim(target[atIdx+1:], "> ")
		if domain != "" {
			return strings.ToLower(domain)
		}
	}
	if fallback != "" {
		host, _, err := net.SplitHostPort(fallback)
		if err == nil {
			return strings.ToLower(host)
		}
		return strings.ToLower(fallback)
	}
	return "example.invalid"
}

func extractHostDomain(host, fallbackAddr string) string {
	cleanHost := strings.TrimSpace(host)
	if cleanHost != "" {
		h, _, err := net.SplitHostPort(cleanHost)
		if err == nil && h != "" {
			return strings.ToLower(h)
		}
		if cleanHost != "" {
			return strings.ToLower(cleanHost)
		}
	}
	return extractDomain(fallbackAddr, "")
}

func (s *SMTPSender) generateMessageID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	domain := extractHostDomain(s.cfg.Host, s.cfg.Mail)
	return fmt.Sprintf("<%d.%s@%s>", time.Now().UnixNano(), hex.EncodeToString(b), domain)
}

func (s *SMTPSender) generateBoundary() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "=_boundary_" + hex.EncodeToString(b)
}

func encodeMIMEHeader(val string) string {
	for i := range len(val) {
		if val[i] > 127 {
			return mime.BEncoding.Encode("UTF-8", val)
		}
	}
	return val
}

func encodeQuotedPrintable(s string) string {
	var buf bytes.Buffer
	w := newQuotedPrintableWriter(&buf)
	if _, err := w.Write([]byte(s)); err != nil {
		return s
	}
	if err := w.Close(); err != nil {
		return s
	}
	return buf.String()
}

func sanitizeHeaderValue(val string) string {
	return strings.TrimSpace(addressSanitizer.Replace(val))
}

func formatHeaderAddressList(addrs []string) string {
	cleaned := make([]string, 0, len(addrs))
	for _, addr := range addrs {
		sanitized := sanitizeHeaderValue(addr)
		if sanitized != "" {
			cleaned = append(cleaned, sanitized)
		}
	}
	return strings.Join(cleaned, ", ")
}

func writeAddressHeaders(sb *strings.Builder, msg *Message) {
	toHeader := formatHeaderAddressList(msg.To)
	if toHeader == "" {
		toHeader = "undisclosed-recipients:;"
	}
	sb.WriteString("\r\nTo: ")
	sb.WriteString(toHeader)

	if ccHeader := formatHeaderAddressList(msg.CC); ccHeader != "" {
		sb.WriteString("\r\nCc: ")
		sb.WriteString(ccHeader)
	}
}

func formatReplyTo(raw string) string {
	sanitized := sanitizeHeaderValue(raw)
	if sanitized == "" {
		return ""
	}
	if parsed, err := mail.ParseAddress(sanitized); err == nil && parsed.Address != "" && parsed.Name != "" {
		return fmt.Sprintf("%s <%s>", encodeMIMEHeader(parsed.Name), parsed.Address)
	}
	return sanitized
}

func (s *SMTPSender) buildMIMEMessage(msg *Message) []byte {
	var sb strings.Builder

	fromName := s.cfg.FromName
	if fromName == "" {
		fromName = s.siteName
	}

	fromHeader := s.cfg.Mail
	if fromName != "" {
		fromHeader = fmt.Sprintf("%s <%s>", encodeMIMEHeader(fromName), s.cfg.Mail)
	}

	sb.WriteString("From: ")
	sb.WriteString(fromHeader)
	writeAddressHeaders(&sb, msg)
	sb.WriteString("\r\nSubject: ")
	sb.WriteString(encodeMIMEHeader(sanitizeHeaderValue(msg.Subject)))
	sb.WriteString("\r\nDate: ")
	sb.WriteString(time.Now().Format(time.RFC1123Z))
	sb.WriteString("\r\nMessage-ID: ")
	sb.WriteString(s.generateMessageID())
	sb.WriteString("\r\nMIME-Version: 1.0\r\n")

	if replyTo := formatReplyTo(msg.ReplyTo); replyTo != "" {
		sb.WriteString("Reply-To: ")
		sb.WriteString(replyTo)
		sb.WriteString("\r\n")
	}

	bodyText := msg.BodyText
	bodyHTML := msg.BodyHTML

	if len(msg.Attachments) > 0 {
		mixedBoundary := s.generateBoundary()
		sb.WriteString("Content-Type: multipart/mixed; boundary=\"")
		sb.WriteString(mixedBoundary)
		sb.WriteString("\"\r\n\r\n")

		switch {
		case bodyHTML != "" && bodyText != "":
			altBoundary := s.generateBoundary()
			sb.WriteString("--")
			sb.WriteString(mixedBoundary)
			sb.WriteString("\r\nContent-Type: multipart/alternative; boundary=\"")
			sb.WriteString(altBoundary)
			sb.WriteString("\"\r\n\r\n")

			s.writeAlternativeParts(&sb, altBoundary, bodyText, bodyHTML)

			sb.WriteString("--")
			sb.WriteString(altBoundary)
			sb.WriteString("--\r\n")
		case bodyHTML != "":
			sb.WriteString("--")
			sb.WriteString(mixedBoundary)
			sb.WriteString("\r\nContent-Type: text/html; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
			sb.WriteString(encodeQuotedPrintable(bodyHTML))
			sb.WriteString("\r\n")
		default:
			sb.WriteString("--")
			sb.WriteString(mixedBoundary)
			sb.WriteString("\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
			sb.WriteString(encodeQuotedPrintable(bodyText))
			sb.WriteString("\r\n")
		}

		for _, att := range msg.Attachments {
			sb.WriteString("--")
			sb.WriteString(mixedBoundary)
			sb.WriteString("\r\n")
			s.writeAttachmentPart(&sb, att)
		}

		sb.WriteString("--")
		sb.WriteString(mixedBoundary)
		sb.WriteString("--\r\n")
		return []byte(sb.String())
	}

	if bodyHTML != "" && bodyText != "" {
		altBoundary := s.generateBoundary()
		sb.WriteString("Content-Type: multipart/alternative; boundary=\"")
		sb.WriteString(altBoundary)
		sb.WriteString("\"\r\n\r\n")

		s.writeAlternativeParts(&sb, altBoundary, bodyText, bodyHTML)

		sb.WriteString("--")
		sb.WriteString(altBoundary)
		sb.WriteString("--\r\n")
		return []byte(sb.String())
	}

	if bodyHTML != "" {
		sb.WriteString("Content-Type: text/html; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
		sb.WriteString(encodeQuotedPrintable(bodyHTML))
		return []byte(sb.String())
	}

	sb.WriteString("Content-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
	sb.WriteString(encodeQuotedPrintable(bodyText))
	return []byte(sb.String())
}

func (s *SMTPSender) writeAlternativeParts(sb *strings.Builder, boundary, bodyText, bodyHTML string) {
	if bodyText != "" {
		sb.WriteString("--")
		sb.WriteString(boundary)
		sb.WriteString("\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
		sb.WriteString(encodeQuotedPrintable(bodyText))
		sb.WriteString("\r\n")
	}

	if bodyHTML != "" {
		sb.WriteString("--")
		sb.WriteString(boundary)
		sb.WriteString("\r\nContent-Type: text/html; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
		sb.WriteString(encodeQuotedPrintable(bodyHTML))
		sb.WriteString("\r\n")
	}
}

func (s *SMTPSender) writeAttachmentPart(sb *strings.Builder, att Attachment) {
	mimeType := att.MIMEType
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	encodedFilename := encodeMIMEHeader(att.Filename)

	sb.WriteString("Content-Type: ")
	sb.WriteString(mimeType)
	sb.WriteString("; name=\"")
	sb.WriteString(encodedFilename)
	sb.WriteString("\"\r\nContent-Disposition: attachment; filename=\"")
	sb.WriteString(encodedFilename)
	sb.WriteString("\"\r\nContent-Transfer-Encoding: base64\r\n\r\n")

	raw := att.ContentBase64
	for len(raw) > 76 {
		sb.WriteString(raw[:76])
		sb.WriteString("\r\n")
		raw = raw[76:]
	}
	sb.WriteString(raw)
	sb.WriteString("\r\n")
}
