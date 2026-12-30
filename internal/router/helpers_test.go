package router

import (
	"context"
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
	attachmentFlags []bool
	delay           time.Duration
	mu              sync.Mutex
}

func newMockSender(name string, err error) *mockSender {
	return &mockSender{name: name, err: err}
}

func (m *mockSender) Name() string {
	return m.name
}

func (m *mockSender) Send(_ context.Context, msg *sender.Message, sendAttachments bool) error {
	time.Sleep(m.delay)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.received = append(m.received, msg)
	m.attachmentFlags = append(m.attachmentFlags, sendAttachments)
	return m.err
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
