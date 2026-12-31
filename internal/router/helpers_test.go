package router

import (
	"bytes"
	"context"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/webstudiobond/go-notifier/internal/config"
	"github.com/webstudiobond/go-notifier/internal/sender"
)

type mockSender struct {
	name            string
	err             error
	received        []*sender.Message
	sendFunc        func(context.Context, *sender.Message) error
	attachmentFlags []bool
	mu              sync.Mutex
}

func newMockSender(name string, err error) *mockSender {
	return &mockSender{name: name, err: err}
}

func (m *mockSender) Name() string {
	return m.name
}

func (m *mockSender) Send(ctx context.Context, msg *sender.Message, sendAttachments bool) error {
	m.mu.Lock()
	m.received = append(m.received, msg)
	m.attachmentFlags = append(m.attachmentFlags, sendAttachments)
	fn := m.sendFunc
	err := m.err
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, msg)
	}
	return err
}

func (m *mockSender) calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.received)
}

func (m *mockSender) call(index int) (*sender.Message, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.received[index], m.attachmentFlags[index]
}

type mockChannels map[string]*mockSender

func newMockChannels(names ...string) mockChannels {
	channels := make(mockChannels, len(names))
	for _, name := range names {
		channels[name] = newMockSender(name, nil)
	}
	return channels
}

func newHookedChannels(hook func(context.Context, *sender.Message) error, names ...string) mockChannels {
	channels := newMockChannels(names...)
	for _, mock := range channels {
		mock.sendFunc = hook
	}
	return channels
}

func newBlockingChannels(release <-chan struct{}, names ...string) mockChannels {
	return newHookedChannels(func(ctx context.Context, _ *sender.Message) error {
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, names...)
}

func (c mockChannels) senders() map[string]sender.Sender {
	senders := make(map[string]sender.Sender, len(c))
	for name, mock := range c {
		senders[name] = mock
	}
	return senders
}

func (c mockChannels) fail(name string, err error) {
	c[name].err = err
}

func (c mockChannels) calls(name string) int {
	return c[name].calls()
}

func withNilDrivers(senders map[string]sender.Sender, names ...string) map[string]sender.Sender {
	for _, name := range names {
		senders[name] = nil
	}
	return senders
}

func freshContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), time.Second)
}

func expiredContext() (context.Context, context.CancelFunc) {
	return context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
}

func subjectRule(pattern string, attachments bool, channels ...string) config.SubjectRule {
	return config.SubjectRule{MatchRegex: regexp.MustCompile(pattern), Channels: channels, Attachments: attachments}
}

func deliveryTarget(attachments bool, channels ...string) *config.DeliveryTarget {
	return &config.DeliveryTarget{Channels: channels, Attachments: attachments}
}

func routeGroup(target *config.DeliveryTarget, rules []config.SubjectRule, emails ...string) config.RouteGroup {
	return config.RouteGroup{Default: target, Emails: emails, Rules: rules}
}

func plainMessage(recipient, subject string) *sender.Message {
	return &sender.Message{Subject: subject, To: []string{recipient}}
}

func htmlMessage(recipient, subject, body string) *sender.Message {
	return &sender.Message{Subject: subject, BodyHTML: body, To: []string{recipient}}
}

func renderTargets(targets []MessengerTarget) string {
	parts := make([]string, 0, len(targets))
	for _, target := range targets {
		if target.SendAttachments {
			parts = append(parts, target.Name+"*")
			continue
		}
		parts = append(parts, target.Name)
	}
	return strings.Join(parts, " ")
}

func captureLogs(t *testing.T, level slog.Level) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: level})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &buf
}

func logLine(output, marker string) string {
	for line := range strings.SplitSeq(strings.TrimSpace(output), "\n") {
		if strings.Contains(line, marker) {
			return line
		}
	}
	return ""
}

func drainRouter(t *testing.T, r *Router) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	return r.Drain(ctx)
}

func (r *Router) inFlightDeliveries() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.inFlight
}

func (r *Router) isDraining() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.draining
}

func assertEqual[T comparable](t *testing.T, name string, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

var (
	salesRouting = []config.RouteGroup{
		routeGroup(deliveryTarget(false, "ntfy"), []config.SubjectRule{subjectRule(`(?i)html`, true, "tg")}, "sales@example.com"),
		routeGroup(nil, []config.SubjectRule{subjectRule(`(?i)skip`, false, "ntfy")}, "ignored@example.com"),
	}

	opsRouting = []config.RouteGroup{
		routeGroup(deliveryTarget(false, "matrix", "ntfy", "tg"), nil, "ops@example.com"),
	}
)
