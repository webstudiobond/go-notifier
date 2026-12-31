package router

import (
	"context"
	"encoding/base64"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/go-notifier/internal/config"
	"github.com/webstudiobond/go-notifier/internal/sender"
)

func TestRouter_ResolveMessengerTargets(t *testing.T) {
	cfg := &config.Config{Routing: []config.RouteGroup{
		routeGroup(
			deliveryTarget(false, "ntfy-orders"),
			[]config.SubjectRule{
				subjectRule(`(?i)order`, false, "ntfy-orders", "tg-sales"),
				subjectRule(`(?i)order|contact`, true, "tg-sales"),
			},
			"sales@example.com", "orders@example.com",
		),
		routeGroup(nil, []config.SubjectRule{subjectRule(`(?i)lead|contact`, true, "matrix-mkt", "tg-sales", "unregistered")}, "marketing@example.com"),
		routeGroup(deliveryTarget(true, "ntfy-admin"), nil, "admin@example.com"),
	}}
	channels := newMockChannels("ntfy-orders", "tg-sales", "matrix-mkt", "ntfy-admin")
	r := NewRouter(cfg, newMockSender("smtp", nil), channels.senders())

	tests := []struct {
		name string
		msg  *sender.Message
		want string
	}{
		{name: "nil message returns nil", msg: nil, want: ""},
		{name: "unmatched customer email returns nil", msg: plainMessage("customer@example.org", "Password reset"), want: ""},
		{
			name: "display name is normalized and first matching rule wins",
			msg:  plainMessage("Sales Desk <sales@example.com>", "New order #42"),
			want: "ntfy-orders tg-sales",
		},
		{name: "default target used when no rule matches", msg: plainMessage("orders@example.com", "General question"), want: "ntfy-orders"},
		{name: "group without default emits nothing on no rule match", msg: plainMessage("marketing@example.com", "Weekly digest"), want: ""},
		{name: "unregistered channel is skipped", msg: plainMessage("marketing@example.com", "Lead"), want: "matrix-mkt* tg-sales*"},
		{
			name: "recipients across to cc bcc merge and OR attachments",
			msg: &sender.Message{
				To:      []string{"sales@example.com", "orders@example.com"},
				CC:      []string{"marketing@example.com"},
				BCC:     []string{"admin@example.com"},
				Subject: "Order contact request",
			},
			want: "matrix-mkt* ntfy-admin* ntfy-orders tg-sales*",
		},
		{name: "default target forwards attachments", msg: plainMessage("admin@example.com", "Weekly report"), want: "ntfy-admin*"},
		{name: "blank recipients ignored", msg: &sender.Message{To: []string{"   ", ""}, Subject: "Order"}, want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertEqual(t, "targets", renderTargets(r.ResolveMessengerTargets(tt.msg)), tt.want)
		})
	}
}

func TestRouter_ResolvesNothingWithoutRoutingOrChannels(t *testing.T) {
	msg := plainMessage("sales@example.com", "HTML order")
	smtp := newMockSender("smtp", nil)

	routers := map[string]*Router{
		"nil config":      NewRouter(nil, smtp, nil),
		"nil channels":    NewRouter(&config.Config{Routing: salesRouting}, smtp, nil),
		"empty channels":  NewRouter(&config.Config{Routing: salesRouting}, smtp, map[string]sender.Sender{}),
		"routing omitted": NewRouter(&config.Config{}, smtp, newMockChannels("tg").senders()),
	}
	for name, r := range routers {
		t.Run(name, func(t *testing.T) {
			assertEqual(t, "targets", renderTargets(r.ResolveMessengerTargets(msg)), "")
		})
	}
}

func TestRouter_ResolveMessengerTargets_SkipsNilDrivers(t *testing.T) {
	cfg := &config.Config{Routing: opsRouting}
	tests := []struct {
		name     string
		channels map[string]sender.Sender
		want     string
	}{
		{
			name:     "only nil drivers resolve nothing",
			channels: withNilDrivers(newMockChannels("tg", "ntfy", "matrix").senders(), "tg", "ntfy", "matrix"),
		},
		{
			name:     "nil drivers are skipped while live ones resolve",
			channels: withNilDrivers(newMockChannels("tg", "ntfy", "matrix").senders(), "tg", "matrix"),
			want:     "ntfy",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewRouter(cfg, newMockSender("smtp", nil), tt.channels)

			assertEqual(t, "targets", renderTargets(r.ResolveMessengerTargets(plainMessage("ops@example.com", "Alert"))), tt.want)
		})
	}
}

func TestRouter_Dispatch_NilDriverIsSkippedSafely(t *testing.T) {
	smtp := newMockSender("smtp", nil)
	mocks := newMockChannels("tg", "ntfy", "matrix")
	r := NewRouter(&config.Config{Routing: opsRouting}, smtp, withNilDrivers(mocks.senders(), "tg", "matrix"))

	err := r.Dispatch(context.Background(), plainMessage("ops@example.com", "Alert"))

	assertEqual(t, "error", err, error(nil))
	assertEqual(t, "drain", drainRouter(t, r), error(nil))
	assertEqual(t, "smtp calls", smtp.calls(), 1)
	for _, name := range slices.Sorted(maps.Keys(mocks)) {
		want := 1
		if r.channels[name] == nil {
			want = 0
		}
		assertEqual(t, "calls for "+name, mocks.calls(name), want)
	}
}

func TestRouter_Dispatch_RejectsInvalidMessages(t *testing.T) {
	channels := newMockChannels("tg", "ntfy", "matrix")
	routed := NewRouter(&config.Config{Routing: opsRouting}, newMockSender("smtp", nil), channels.senders())

	tests := []struct {
		name    string
		router  *Router
		msg     *sender.Message
		wantErr error
		want    string
	}{
		{name: "nil message", router: routed, msg: nil, wantErr: ErrMissingSMTPRecipients},
		{name: "no recipients", router: routed, msg: &sender.Message{Subject: "Hello"}, wantErr: ErrMissingSMTPRecipients},
		{name: "blank recipients only", router: routed, msg: &sender.Message{To: []string{" ", ""}, Subject: "Hello"}, wantErr: ErrMissingSMTPRecipients},
		{name: "nil smtp sender", router: NewRouter(&config.Config{Routing: opsRouting}, nil, channels.senders()), msg: plainMessage("user@example.com", "Hello"), want: "smtp sender is not configured"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.router.Dispatch(context.Background(), tt.msg)
			switch {
			case tt.wantErr != nil:
				assertEqual(t, "error", errors.Is(err, tt.wantErr), true)
			case tt.want != "":
				assertEqual(t, "error", err != nil && strings.Contains(err.Error(), tt.want), true)
			default:
				assertEqual(t, "error", err, error(nil))
			}

			assertEqual(t, "in-flight deliveries", tt.router.inFlightDeliveries(), 0)
			assertEqual(t, "drain", drainRouter(t, tt.router), error(nil))
			for _, name := range slices.Sorted(maps.Keys(channels)) {
				assertEqual(t, "calls for "+name, channels.calls(name), 0)
			}
		})
	}
}

func TestRouter_Dispatch_MessengerPayload(t *testing.T) {
	htmlBody := "<p>Hello <b>World</b></p>"

	tests := []struct {
		message         func() *sender.Message
		name            string
		channel         string
		wantAttachments int
		wantFlag        bool
		wantSynthesized bool
	}{
		{
			name:            "html body becomes plain text with a synthesized page",
			message:         func() *sender.Message { return htmlMessage("sales@example.com", "HTML order", htmlBody) },
			channel:         "tg",
			wantFlag:        true,
			wantAttachments: 1,
			wantSynthesized: true,
		},
		{
			name: "existing html attachment suppresses synthesis",
			message: func() *sender.Message {
				msg := htmlMessage("sales@example.com", "HTML existing", htmlBody)
				msg.Attachments = []sender.Attachment{{Filename: "existing.HTML", MIMEType: "application/octet-stream", ContentBase64: "QQ=="}}
				return msg
			},
			channel:         "tg",
			wantFlag:        true,
			wantAttachments: 1,
		},
		{
			name: "default target receives attachments without the forwarding flag",
			message: func() *sender.Message {
				msg := plainMessage("sales@example.com", "General question")
				msg.Attachments = []sender.Attachment{{Filename: "notes.txt", ContentBase64: "QQ=="}}
				return msg
			},
			channel:         "ntfy",
			wantFlag:        false,
			wantAttachments: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			smtp := newMockSender("smtp", nil)
			channels := newMockChannels("tg", "ntfy")
			r := NewRouter(&config.Config{Routing: salesRouting}, smtp, channels.senders())
			msg := tt.message()
			originalAttachments := len(msg.Attachments)

			if err := r.Dispatch(context.Background(), msg); err != nil {
				t.Fatalf("Dispatch unexpected error: %v", err)
			}
			assertEqual(t, "drain", drainRouter(t, r), error(nil))

			assertEqual(t, "smtp calls", smtp.calls(), 1)
			delivered, attachments := smtp.call(0)
			assertEqual(t, "smtp attachments flag", attachments, true)
			assertEqual(t, "smtp receives the original message", delivered == msg, true)

			channel := channels[tt.channel]
			assertEqual(t, "channel calls", channel.calls(), 1)
			received, attachments := channel.call(0)
			assertEqual(t, "channel attachments flag", attachments, tt.wantFlag)
			assertEqual(t, "channel attachments", len(received.Attachments), tt.wantAttachments)
			assertEqual(t, "channel html body", received.BodyHTML, "")
			assertEqual(t, "original message untouched", len(msg.Attachments), originalAttachments)
			if tt.channel == "tg" {
				assertEqual(t, "plain text conversion", strings.Contains(received.BodyText, "Hello"), true)
			}

			synthesized := slices.ContainsFunc(received.Attachments, func(att sender.Attachment) bool {
				return att.Filename == "message.html"
			})
			assertEqual(t, "synthesized page present", synthesized, tt.wantSynthesized)
			if !tt.wantSynthesized {
				return
			}
			decoded, err := base64.StdEncoding.DecodeString(received.Attachments[0].ContentBase64)
			assertEqual(t, "decode synthesized page", err, error(nil))
			assertEqual(t, "synthesized page content", string(decoded), htmlBody)
		})
	}
}

func TestRouter_Dispatch_RecipientLists(t *testing.T) {
	tests := []struct {
		message     func() *sender.Message
		name        string
		wantTGCalls int
	}{
		{
			name:        "unmatched recipient reaches only smtp",
			message:     func() *sender.Message { return htmlMessage("customer@example.org", "HTML question", "<p>Question</p>") },
			wantTGCalls: 0,
		},
		{
			name: "cc recipient triggers routing",
			message: func() *sender.Message {
				msg := htmlMessage("customer@example.org", "HTML question", "<p>Question</p>")
				msg.CC = []string{"sales@example.com"}
				return msg
			},
			wantTGCalls: 1,
		},
		{
			name: "bcc recipient triggers routing",
			message: func() *sender.Message {
				msg := htmlMessage("customer@example.org", "HTML question", "<p>Question</p>")
				msg.BCC = []string{"Sales <SALES@Example.com>"}
				return msg
			},
			wantTGCalls: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			smtp := newMockSender("smtp", nil)
			channels := newMockChannels("tg", "ntfy")
			r := NewRouter(&config.Config{Routing: salesRouting}, smtp, channels.senders())

			if err := r.Dispatch(context.Background(), tt.message()); err != nil {
				t.Fatalf("Dispatch unexpected error: %v", err)
			}
			assertEqual(t, "drain", drainRouter(t, r), error(nil))
			assertEqual(t, "smtp calls", smtp.calls(), 1)
			assertEqual(t, "tg calls", channels.calls("tg"), tt.wantTGCalls)
			assertEqual(t, "ntfy calls", channels.calls("ntfy"), 0)
		})
	}
}

func TestRouter_Dispatch_SMTPFailureStillReachesMessengers(t *testing.T) {
	smtp := newMockSender("smtp", errors.New("smtp down"))
	channels := newMockChannels("tg", "ntfy", "matrix")
	r := NewRouter(&config.Config{Routing: opsRouting}, smtp, channels.senders())

	err := r.Dispatch(context.Background(), plainMessage("ops@example.com", "Alert"))

	if err == nil || err.Error() != "sender smtp error: smtp down" {
		t.Fatalf("expected %q, got %v", "sender smtp error: smtp down", err)
	}
	assertEqual(t, "drain", drainRouter(t, r), error(nil))
	assertEqual(t, "smtp calls", smtp.calls(), 1)
	for _, name := range slices.Sorted(maps.Keys(channels)) {
		assertEqual(t, "calls for "+name, channels.calls(name), 1)
	}
}

func TestRouter_Dispatch_MessengerFailureDoesNotAffectResult(t *testing.T) {
	smtp := newMockSender("smtp", nil)
	channels := newMockChannels("tg", "ntfy", "matrix")
	channels.fail("ntfy", errors.New("ntfy down"))
	r := NewRouter(&config.Config{Routing: opsRouting}, smtp, channels.senders())

	err := r.Dispatch(context.Background(), plainMessage("ops@example.com", "Alert"))

	assertEqual(t, "error", err, error(nil))
	assertEqual(t, "drain", drainRouter(t, r), error(nil))
	assertEqual(t, "smtp calls", smtp.calls(), 1)
	for _, name := range slices.Sorted(maps.Keys(channels)) {
		assertEqual(t, "calls for "+name, channels.calls(name), 1)
	}
}

func TestRouter_Dispatch_ReturnsBeforeMessengersComplete(t *testing.T) {
	release := make(chan struct{})
	smtp := newMockSender("smtp", nil)
	channels := newBlockingChannels(release, "tg")
	r := NewRouter(&config.Config{Routing: salesRouting}, smtp, channels.senders())

	start := time.Now()
	err := r.Dispatch(context.Background(), htmlMessage("sales@example.com", "HTML order", "<p>Body</p>"))
	elapsed := time.Since(start)

	assertEqual(t, "error", err, error(nil))
	assertEqual(t, "smtp calls", smtp.calls(), 1)
	assertEqual(t, "prompt return", elapsed < 500*time.Millisecond, true)
	assertEqual(t, "in-flight deliveries", r.inFlightDeliveries(), 1)
	close(release)
	assertEqual(t, "drain", drainRouter(t, r), error(nil))
	assertEqual(t, "in-flight after drain", r.inFlightDeliveries(), 0)
}

func TestNewRouter_IgnoresBlankEmails(t *testing.T) {
	cfg := &config.Config{Routing: []config.RouteGroup{
		routeGroup(deliveryTarget(false, "tg"), nil, "", "   ", "team@example.net"),
	}}
	r := NewRouter(cfg, newMockSender("smtp", nil), newMockChannels("tg").senders())

	assertEqual(t, "indexed emails", len(r.emailToGroup), 1)
}

func TestNewRouter_BackgroundDispatcherDefaults(t *testing.T) {
	r := NewRouter(nil, nil, nil)

	assertEqual(t, "messenger timeout", r.messengerTimeout, defaultMessengerDeliveryTimeout)
	assertEqual(t, "draining", r.isDraining(), false)
	assertEqual(t, "in-flight deliveries", r.inFlightDeliveries(), 0)
	assertEqual(t, "lifecycle context alive", r.bgCtx.Err(), error(nil))
}

func TestNewRouter_OwnsChannelMap(t *testing.T) {
	input := newMockChannels("tg").senders()
	r := NewRouter(&config.Config{Routing: opsRouting}, newMockSender("smtp", nil), input)
	late := newMockSender("ntfy", nil)
	input["ntfy"] = late

	if err := r.Dispatch(context.Background(), plainMessage("ops@example.com", "Alert")); err != nil {
		t.Fatalf("Dispatch unexpected error: %v", err)
	}
	assertEqual(t, "drain", drainRouter(t, r), error(nil))
	assertEqual(t, "late sender calls", late.calls(), 0)
}

func TestRouter_Dispatch_UsesConfiguredChannelNameAndFallbackSMTPName(t *testing.T) {
	cfg := &config.Config{Routing: []config.RouteGroup{
		routeGroup(deliveryTarget(false, "ntfy-orders"), nil, "orders@example.com"),
	}}
	smtp := newMockSender("", errors.New("smtp boom"))
	driver := newMockSender("ntfy", errors.New("ntfy boom"))
	r := NewRouter(cfg, smtp, map[string]sender.Sender{"ntfy-orders": driver})

	err := r.Dispatch(context.Background(), plainMessage("orders@example.com", "Order"))

	if err == nil || err.Error() != "sender smtp error: smtp boom" {
		t.Fatalf("expected %q, got %v", "sender smtp error: smtp boom", err)
	}
	assertEqual(t, "drain", drainRouter(t, r), error(nil))
	assertEqual(t, "smtp calls", smtp.calls(), 1)
	assertEqual(t, "channel calls", driver.calls(), 1)
}
