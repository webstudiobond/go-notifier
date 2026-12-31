package router

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/webstudiobond/go-notifier/internal/sender"
)

const (
	maxConcurrentMessengerDeliveries = 8
	defaultMessengerDeliveryTimeout  = 30 * time.Second
)

type dispatchJob struct {
	driver          sender.Sender
	payload         *sender.Message
	name            string
	sendAttachments bool
}

type admittedTarget struct {
	driver sender.Sender
	target MessengerTarget
}

type messengerPayload struct {
	page     sender.Attachment
	bodyText string
	hasPage  bool
}

func hasHTMLAttachment(attachments []sender.Attachment) bool {
	for _, att := range attachments {
		if strings.HasSuffix(strings.ToLower(att.Filename), ".html") || strings.EqualFold(att.MIMEType, "text/html") {
			return true
		}
	}
	return false
}

func prepareMessengerPayload(msg *sender.Message, withPage bool) messengerPayload {
	payload := messengerPayload{bodyText: msg.BodyText}
	if payload.bodyText == "" && msg.BodyHTML != "" {
		payload.bodyText = sender.HTMLToPlainText(msg.BodyHTML)
	}
	if withPage && msg.BodyHTML != "" && !hasHTMLAttachment(msg.Attachments) {
		payload.page = sender.Attachment{
			Filename:      "message.html",
			MIMEType:      "text/html",
			ContentBase64: base64.StdEncoding.EncodeToString([]byte(msg.BodyHTML)),
		}
		payload.hasPage = true
	}
	return payload
}

func (p messengerPayload) build(msg *sender.Message, sendAttachments bool) *sender.Message {
	res := &sender.Message{
		To:          slices.Clone(msg.To),
		CC:          slices.Clone(msg.CC),
		BCC:         slices.Clone(msg.BCC),
		Subject:     msg.Subject,
		BodyText:    p.bodyText,
		BodyHTML:    "",
		Attachments: slices.Clone(msg.Attachments),
	}

	if sendAttachments && p.hasPage {
		res.Attachments = append(res.Attachments, p.page)
	}
	return res
}

func (r *Router) backgroundContext(_ context.Context) context.Context {
	if r.bgCtx != nil {
		return r.bgCtx
	}
	return context.Background()
}

func (r *Router) launchMessengers(lifecycle context.Context, msg *sender.Message) {
	targets := r.ResolveMessengerTargets(msg)
	slog.Debug(
		"resolved notification targets",
		"subject", msg.Subject,
		"messenger_count", len(targets),
	)

	admitted := r.admitTargets(targets)
	if len(admitted) == 0 {
		return
	}

	withPage := slices.ContainsFunc(admitted, func(entry admittedTarget) bool {
		return entry.target.SendAttachments
	})
	payload := prepareMessengerPayload(msg, withPage)
	for _, entry := range admitted {
		go r.runDelivery(lifecycle, dispatchJob{
			driver:          entry.driver,
			payload:         payload.build(msg, entry.target.SendAttachments),
			name:            entry.target.Name,
			sendAttachments: entry.target.SendAttachments,
		})
	}
}

func (r *Router) admitTargets(targets []MessengerTarget) []admittedTarget {
	admitted := make([]admittedTarget, 0, len(targets))
	for _, target := range targets {
		reason := r.reserveSlot()
		if reason != "" {
			slog.Warn("messenger dispatch skipped", "channel", target.Name, "reason", reason)
			continue
		}
		admitted = append(admitted, admittedTarget{driver: r.channels[target.Name], target: target})
	}
	return admitted
}

func (r *Router) reserveSlot() string {
	r.mu.Lock()
	defer r.mu.Unlock()

	reason := ""
	switch {
	case r.draining:
		reason = "daemon is shutting down"
	case r.inFlight >= maxConcurrentMessengerDeliveries:
		reason = "delivery slots saturated"
	}
	if reason == "" {
		r.inFlight++
		r.wg.Add(1)
	}
	return reason
}

func (r *Router) runDelivery(lifecycle context.Context, job dispatchJob) {
	defer r.wg.Done()
	defer r.releaseSlot()
	r.deliver(lifecycle, job)
}

func (r *Router) releaseSlot() {
	r.mu.Lock()
	r.inFlight--
	r.mu.Unlock()
}

func (r *Router) effectiveMessengerTimeout() time.Duration {
	if r.messengerTimeout > 0 {
		return r.messengerTimeout
	}
	return defaultMessengerDeliveryTimeout
}

func (r *Router) deliver(lifecycle context.Context, job dispatchJob) {
	ctx, cancel := context.WithTimeout(lifecycle, r.effectiveMessengerTimeout())
	defer cancel()

	err := job.driver.Send(ctx, job.payload, job.sendAttachments)
	switch {
	case err == nil:
		slog.Debug("channel delivery succeeded", "channel", job.name)
	case lifecycle.Err() != nil:
		slog.Debug("messenger delivery aborted by shutdown", "channel", job.name, "error", err)
	default:
		slog.Error("messenger delivery failed", "channel", job.name, "timed_out", sender.IsTimeoutError(err))
		slog.Debug("messenger delivery failure detail", "channel", job.name, "error", err)
	}
}

func (r *Router) drainMessengers(ctx context.Context) error {
	r.mu.Lock()
	r.draining = true
	pending := r.inFlight
	r.mu.Unlock()
	if pending == 0 {
		r.wg.Wait()
		r.releaseLifecycle()
		return nil
	}

	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		r.releaseLifecycle()
		return nil
	case <-ctx.Done():
		r.mu.Lock()
		aborted := r.inFlight
		r.mu.Unlock()

		r.releaseLifecycle()
		<-done

		if aborted == 0 {
			return nil
		}
		slog.Warn("messenger drain deadline exceeded", "aborted", aborted, "timed_out", errors.Is(ctx.Err(), context.DeadlineExceeded))
		return fmt.Errorf("drain messenger deliveries: %w", ctx.Err())
	}
}

func (r *Router) releaseLifecycle() {
	if r.bgCancel != nil {
		r.bgCancel()
	}
}
