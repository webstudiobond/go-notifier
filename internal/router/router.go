// Package router manages privacy filtering and multi-channel message dispatching.
package router

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/webstudiobond/go-notifier/internal/config"
	"github.com/webstudiobond/go-notifier/internal/sender"
)

// ErrMissingSMTPRecipients indicates that SMTP delivery was requested without any recipient addresses.
var ErrMissingSMTPRecipients = errors.New("cannot deliver mail: recipient list (to) is required for SMTP delivery")

// Router handles recipient segregation, route matching, and concurrent channel dispatch.
type Router struct {
	adminEmails         map[string]struct{}
	senders             map[string]sender.Sender
	routes              []config.RouteRule
	defaultChannels     []string
	adminFilterRequired bool
	smtpEnabled         bool
}

// NewRouter constructs an initialized Router instance.
func NewRouter(cfg *config.Config, senders map[string]sender.Sender) *Router {
	emailMap := make(map[string]struct{}, len(cfg.AdminEmails))
	for _, em := range cfg.AdminEmails {
		clean := strings.ToLower(strings.TrimSpace(em))
		if clean != "" {
			emailMap[clean] = struct{}{}
		}
	}

	return &Router{
		senders:             senders,
		adminEmails:         emailMap,
		routes:              cfg.Routes,
		defaultChannels:     cfg.DefaultChannels,
		adminFilterRequired: cfg.AdminFilterRequired,
		smtpEnabled:         cfg.SMTPEnabled,
	}
}

func (r *Router) hasAdminAddress(addrs []string) bool {
	for _, recipient := range addrs {
		clean := strings.ToLower(sender.ExtractEmailAddress(recipient))
		if clean == "" {
			continue
		}
		if _, exists := r.adminEmails[clean]; exists {
			return true
		}
	}
	return false
}

// IsAdminNotification reports whether any recipient across To, CC, or BCC matches the explicit admin email list.
func (r *Router) IsAdminNotification(msg *sender.Message) bool {
	if len(r.adminEmails) == 0 || msg == nil {
		return false
	}

	return r.hasAdminAddress(msg.To) || r.hasAdminAddress(msg.CC) || r.hasAdminAddress(msg.BCC)
}

// ResolveTargets determines target channels and attachment delivery status for a message.
func (r *Router) ResolveTargets(msg *sender.Message) (targets []string, sendAttachments bool) {
	if r.smtpEnabled && r.adminFilterRequired && !r.IsAdminNotification(msg) {
		return []string{"smtp"}, true
	}

	for _, route := range r.routes {
		if route.MatchRegex != nil && route.MatchRegex.MatchString(msg.Subject) {
			if len(route.Targets) > 0 {
				return route.Targets, route.SendAttachments
			}
			return r.defaultChannels, route.SendAttachments
		}
	}

	return r.defaultChannels, false
}

func hasHTMLAttachment(attachments []sender.Attachment) bool {
	for _, att := range attachments {
		if strings.HasSuffix(strings.ToLower(att.Filename), ".html") || strings.EqualFold(att.MIMEType, "text/html") {
			return true
		}
	}
	return false
}

func prepareMessengerMessage(msg *sender.Message, sendAttachments bool) *sender.Message {
	bodyText := msg.BodyText
	if bodyText == "" && msg.BodyHTML != "" {
		bodyText = sender.HTMLToPlainText(msg.BodyHTML)
	}

	res := &sender.Message{
		To:          slices.Clone(msg.To),
		CC:          slices.Clone(msg.CC),
		BCC:         slices.Clone(msg.BCC),
		Subject:     msg.Subject,
		BodyText:    bodyText,
		BodyHTML:    "",
		Attachments: slices.Clone(msg.Attachments),
	}

	if sendAttachments && msg.BodyHTML != "" && !hasHTMLAttachment(res.Attachments) {
		res.Attachments = append(res.Attachments, sender.Attachment{
			Filename:      "message.html",
			MIMEType:      "text/html",
			ContentBase64: base64.StdEncoding.EncodeToString([]byte(msg.BodyHTML)),
		})
	}
	return res
}

// Dispatch concurrently routes and delivers a message to all resolved channels.
func (r *Router) Dispatch(ctx context.Context, msg *sender.Message) error {
	targets, sendAttachments := r.ResolveTargets(msg)
	if len(targets) == 0 {
		return errors.New("no active channels resolved for delivery")
	}

	slog.Debug(
		"resolved notification targets",
		"subject", msg.Subject,
		"is_admin", r.IsAdminNotification(msg),
		"targets", targets,
		"send_attachments", sendAttachments,
	)

	smtpIdx := slices.Index(targets, "smtp")
	if smtpIdx >= 0 && !msg.HasRecipients() {
		if len(targets) == 1 {
			return ErrMissingSMTPRecipients
		}
		slog.Debug("skipping smtp channel because no recipients were provided", "subject", msg.Subject)
		targets = slices.Delete(slices.Clone(targets), smtpIdx, smtpIdx+1)
	}

	var wg sync.WaitGroup
	var errMu sync.Mutex
	var errs []error

	for _, targetName := range targets {
		s, exists := r.senders[targetName]
		if !exists {
			slog.Debug("skipping unregistered channel", "channel", targetName)
			continue
		}

		targetMsg := msg
		if targetName != "smtp" {
			targetMsg = prepareMessengerMessage(msg, sendAttachments)
		}

		wg.Add(1)
		go func(drv sender.Sender, payload *sender.Message) {
			defer wg.Done()
			if err := drv.Send(ctx, payload, sendAttachments); err != nil {
				slog.Debug("channel delivery failed", "channel", drv.Name(), "error", err)
				errMu.Lock()
				errs = append(errs, fmt.Errorf("sender %s error: %w", drv.Name(), err))
				errMu.Unlock()
				return
			}
			slog.Debug("channel delivery succeeded", "channel", drv.Name())
		}(s, targetMsg)
	}

	wg.Wait()

	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return nil
}
