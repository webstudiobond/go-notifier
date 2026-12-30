// Package router manages recipient-based routing and multi-channel message dispatching.
package router

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/webstudiobond/go-notifier/internal/config"
	"github.com/webstudiobond/go-notifier/internal/sender"
)

// ErrMissingSMTPRecipients indicates that SMTP delivery was requested without any recipient addresses.
var ErrMissingSMTPRecipients = errors.New("cannot deliver mail: recipient list (to, cc, or bcc) is required for SMTP delivery")

// MessengerTarget identifies a registered messenger channel and whether attachments should be forwarded.
type MessengerTarget struct {
	Name            string
	SendAttachments bool
}

// Router maps incoming email recipients to messenger channels and dispatches messages concurrently.
type Router struct {
	smtpSender   sender.Sender
	channels     map[string]sender.Sender
	emailToGroup map[string]*config.RouteGroup
}

// NewRouter constructs an initialized Router instance indexed by normalized recipient email addresses.
func NewRouter(cfg *config.Config, smtpSender sender.Sender, channels map[string]sender.Sender) *Router {
	return &Router{
		smtpSender:   smtpSender,
		channels:     maps.Clone(channels),
		emailToGroup: indexRouteGroups(cfg),
	}
}

func indexRouteGroups(cfg *config.Config) map[string]*config.RouteGroup {
	if cfg == nil {
		return nil
	}
	total := 0
	for _, group := range cfg.Routing {
		total += len(group.Emails)
	}
	index := make(map[string]*config.RouteGroup, total)
	for i := range cfg.Routing {
		group := &cfg.Routing[i]
		for _, email := range group.Emails {
			if clean := strings.ToLower(strings.TrimSpace(email)); clean != "" {
				index[clean] = group
			}
		}
	}
	return index
}

func selectGroupTarget(group *config.RouteGroup, subject string) *config.DeliveryTarget {
	for _, rule := range group.Rules {
		if rule.MatchRegex != nil && rule.MatchRegex.MatchString(subject) {
			return &config.DeliveryTarget{
				Channels:    rule.Channels,
				Attachments: rule.Attachments,
			}
		}
	}
	return group.Default
}

// ResolveMessengerTargets resolves unique, deterministically ordered messenger targets for a message.
func (r *Router) ResolveMessengerTargets(msg *sender.Message) []MessengerTarget {
	if msg == nil || len(r.emailToGroup) == 0 || len(r.channels) == 0 {
		return nil
	}

	merged := make(map[string]bool)
	evaluated := make(map[*config.RouteGroup]struct{})

	for _, recipient := range msg.UniqueRecipients() {
		group, ok := r.emailToGroup[strings.ToLower(recipient)]
		if !ok {
			continue
		}
		if _, seen := evaluated[group]; seen {
			continue
		}
		evaluated[group] = struct{}{}

		target := selectGroupTarget(group, msg.Subject)
		if target == nil {
			continue
		}

		for _, name := range target.Channels {
			if _, exists := r.channels[name]; !exists {
				slog.Debug("skipping unregistered channel", "channel", name)
				continue
			}
			merged[name] = merged[name] || target.Attachments
		}
	}

	if len(merged) == 0 {
		return nil
	}

	targets := make([]MessengerTarget, 0, len(merged))
	for name, sendAttachments := range merged {
		targets = append(targets, MessengerTarget{
			Name:            name,
			SendAttachments: sendAttachments,
		})
	}
	slices.SortFunc(targets, func(a, b MessengerTarget) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return targets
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

type dispatchJob struct {
	driver          sender.Sender
	payload         *sender.Message
	name            string
	sendAttachments bool
}

// Dispatch delivers a message concurrently to the mandatory SMTP sender and all matched messenger channels.
func (r *Router) Dispatch(ctx context.Context, msg *sender.Message) error {
	if msg == nil || !msg.HasRecipients() {
		return ErrMissingSMTPRecipients
	}
	if r.smtpSender == nil {
		return errors.New("smtp sender is not configured")
	}

	targets := r.ResolveMessengerTargets(msg)
	slog.Debug(
		"resolved notification targets",
		"subject", msg.Subject,
		"messenger_count", len(targets),
	)

	smtpName := r.smtpSender.Name()
	if smtpName == "" {
		smtpName = "smtp"
	}

	jobs := make([]dispatchJob, 0, len(targets)+1)
	jobs = append(jobs, dispatchJob{
		driver:          r.smtpSender,
		payload:         msg,
		name:            smtpName,
		sendAttachments: true,
	})
	for _, target := range targets {
		jobs = append(jobs, dispatchJob{
			driver:          r.channels[target.Name],
			payload:         prepareMessengerMessage(msg, target.SendAttachments),
			name:            target.Name,
			sendAttachments: target.SendAttachments,
		})
	}

	errs := make([]error, len(jobs))
	var wg sync.WaitGroup
	for i, job := range jobs {
		wg.Go(func() {
			if err := job.driver.Send(ctx, job.payload, job.sendAttachments); err != nil {
				slog.Debug("channel delivery failed", "channel", job.name, "error", err)
				errs[i] = fmt.Errorf("sender %s error: %w", job.name, err)
				return
			}
			slog.Debug("channel delivery succeeded", "channel", job.name)
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}
