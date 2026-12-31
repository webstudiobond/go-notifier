// Package router manages recipient-based routing and multi-channel message dispatching.
package router

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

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

// Router maps incoming email recipients to messenger channels; mail goes out synchronously through SMTP while matched
// messenger channels are handed to a bounded background dispatcher.
type Router struct {
	smtpSender       sender.Sender
	channels         map[string]sender.Sender
	emailToGroup     map[string]*config.RouteGroup
	bgCtx            context.Context
	bgCancel         context.CancelFunc
	messengerTimeout time.Duration
	inFlight         int
	mu               sync.Mutex
	wg               sync.WaitGroup
	draining         bool
}

// NewRouter constructs an initialized Router instance indexed by normalized recipient email addresses.
func NewRouter(cfg *config.Config, smtpSender sender.Sender, channels map[string]sender.Sender) *Router {
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &Router{
		smtpSender:       smtpSender,
		channels:         maps.Clone(channels),
		emailToGroup:     indexRouteGroups(cfg),
		bgCtx:            bgCtx,
		bgCancel:         bgCancel,
		messengerTimeout: defaultMessengerDeliveryTimeout,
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
			if r.channels[name] == nil {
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

// Dispatch delivers a message synchronously through SMTP while matched messenger targets are delivered in background.
// Messengers are best-effort and start alongside SMTP because an order or lead must still reach the operators when the
// mail relay is down, so they neither delay the caller nor change the result, which reflects the SMTP outcome alone.
func (r *Router) Dispatch(ctx context.Context, msg *sender.Message) error {
	if msg == nil || !msg.HasRecipients() {
		return ErrMissingSMTPRecipients
	}
	if r.smtpSender == nil {
		return errors.New("smtp sender is not configured")
	}

	r.launchMessengers(r.backgroundContext(ctx), msg)

	smtpName := r.smtpSender.Name()
	if smtpName == "" {
		smtpName = "smtp"
	}
	if err := r.smtpSender.Send(ctx, msg, true); err != nil {
		slog.Debug("channel delivery failed", "channel", smtpName, "error", err)
		return fmt.Errorf("sender %s error: %w", smtpName, err)
	}
	slog.Debug("channel delivery succeeded", "channel", smtpName)
	return nil
}

// Drain stops admitting new background messenger deliveries and waits for the in-flight ones or until ctx expires.
// Messenger deliveries outlive the HTTP request that produced them, so a shutting-down daemon has to wait for them
// instead of exiting mid-delivery; once ctx expires the remaining deliveries are cancelled to keep shutdown bounded.
func (r *Router) Drain(ctx context.Context) error {
	return r.drainMessengers(ctx)
}
