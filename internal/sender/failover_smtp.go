package sender

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

const defaultPrimarySMTPTimeout = 6 * time.Second

// FailoverSMTPSender wraps a primary SMTP sender with an optional backup relay.
type FailoverSMTPSender struct {
	primary Sender
	backup  Sender
}

// NewFailoverSMTPSender creates an SMTP sender that falls back to backup when primary fails.
func NewFailoverSMTPSender(primary, backup Sender) *FailoverSMTPSender {
	return &FailoverSMTPSender{
		primary: primary,
		backup:  backup,
	}
}

// Name returns the logical SMTP sender identifier.
func (s *FailoverSMTPSender) Name() string {
	return smtpSenderName
}

// Send delivers via primary and falls back to backup on error while the parent context remains active.
func (s *FailoverSMTPSender) Send(ctx context.Context, msg *Message, sendAttachments bool) error {
	if s.primary == nil {
		return errors.New("primary smtp sender is not configured")
	}
	if msg == nil || !msg.HasRecipients() {
		return errEmptyRecipients
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("smtp dispatch cancelled: %w", err)
	}
	if s.backup == nil {
		if err := s.primary.Send(ctx, msg, sendAttachments); err != nil {
			return fmt.Errorf("primary smtp: %w", err)
		}
		return nil
	}

	primaryCtx, cancel := splitPrimaryContext(ctx)
	primaryErr := s.primary.Send(primaryCtx, msg, sendAttachments)
	cancel()
	if primaryErr == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("primary smtp: %w", primaryErr)
	}

	slog.Warn(
		"primary smtp delivery failed, falling back to backup",
		"timed_out", IsTimeoutError(primaryErr),
	)
	slog.Debug("primary smtp delivery failure detail", "error", primaryErr)

	backupErr := s.backup.Send(ctx, msg, sendAttachments)
	if backupErr == nil {
		return nil
	}

	return errors.Join(
		fmt.Errorf("primary smtp: %w", primaryErr),
		fmt.Errorf("backup smtp: %w", backupErr),
	)
}

func splitPrimaryContext(ctx context.Context) (context.Context, context.CancelFunc) {
	timeout := defaultPrimarySMTPTimeout
	if deadline, ok := ctx.Deadline(); ok {
		timeout = max(time.Until(deadline)/2, 0)
	}
	return context.WithTimeout(ctx, timeout)
}
