package router

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/webstudiobond/go-notifier/internal/config"
	"github.com/webstudiobond/go-notifier/internal/sender"
)

func TestRouter_LaunchMessenger_SkipsTargetWhenSaturated(t *testing.T) {
	names := make([]string, 0, maxConcurrentMessengerDeliveries+1)
	for i := range maxConcurrentMessengerDeliveries + 1 {
		names = append(names, fmt.Sprintf("ch-%02d", i))
	}
	skipped := names[len(names)-1]
	release := make(chan struct{})
	channels := newBlockingChannels(release, names...)
	cfg := &config.Config{Routing: []config.RouteGroup{
		routeGroup(deliveryTarget(false, names...), nil, "ops@example.com"),
	}}
	r := NewRouter(cfg, newMockSender("smtp", nil), channels.senders())
	logs := captureLogs(t, slog.LevelWarn)

	err := r.Dispatch(context.Background(), plainMessage("ops@example.com", "Alert"))

	assertEqual(t, "error", err, error(nil))
	assertEqual(t, "in-flight deliveries", r.inFlightDeliveries(), maxConcurrentMessengerDeliveries)
	assertEqual(t, "skipped channel named", strings.Contains(logs.String(), `"channel":"`+skipped+`"`), true)
	assertEqual(t, "saturation reason", strings.Contains(logs.String(), `"reason":"delivery slots saturated"`), true)
	assertEqual(t, "warnings logged", strings.Count(logs.String(), `"level":"WARN"`), 1)

	close(release)
	assertEqual(t, "drain", drainRouter(t, r), error(nil))
	assertEqual(t, "in-flight after drain", r.inFlightDeliveries(), 0)
	for _, name := range names {
		want := 1
		if name == skipped {
			want = 0
		}
		assertEqual(t, "calls for "+name, channels.calls(name), want)
	}
}

func TestRouter_LaunchMessenger_SkipsTargetWhileDraining(t *testing.T) {
	smtp := newMockSender("smtp", nil)
	channels := newMockChannels("tg", "ntfy")
	r := NewRouter(&config.Config{Routing: opsRouting}, smtp, channels.senders())
	assertEqual(t, "initial drain", drainRouter(t, r), error(nil))
	logs := captureLogs(t, slog.LevelWarn)
	msg := htmlMessage("ops@example.com", "HTML alert", "<p>Body</p>")
	msg.Attachments = []sender.Attachment{{Filename: "report.txt", ContentBase64: base64.StdEncoding.EncodeToString([]byte("report"))}}

	err := r.Dispatch(context.Background(), msg)

	assertEqual(t, "error", err, error(nil))
	assertEqual(t, "smtp calls", smtp.calls(), 1)
	assertEqual(t, "in-flight deliveries", r.inFlightDeliveries(), 0)
	assertEqual(t, "tg calls", channels.calls("tg"), 0)
	assertEqual(t, "ntfy calls", channels.calls("ntfy"), 0)
	assertEqual(t, "shutdown reason", strings.Contains(logs.String(), `"reason":"daemon is shutting down"`), true)
	assertEqual(t, "warnings logged", strings.Count(logs.String(), `"level":"WARN"`), len(channels))
}

func TestRouter_LaunchMessenger_HTMLTargetsSkippedWhileSaturated(t *testing.T) {
	team := make([]string, 0, maxConcurrentMessengerDeliveries)
	for i := range maxConcurrentMessengerDeliveries {
		team = append(team, fmt.Sprintf("team-%02d", i))
	}
	release := make(chan struct{})
	slots := newBlockingChannels(release, team...)
	ops := newMockChannels("matrix", "ntfy", "tg")
	senders := slots.senders()
	maps.Copy(senders, ops.senders())
	cfg := &config.Config{Routing: []config.RouteGroup{
		routeGroup(deliveryTarget(false, team...), nil, "team@example.com"),
		opsRouting[0],
	}}
	r := NewRouter(cfg, newMockSender("smtp", nil), senders)
	if err := r.Dispatch(context.Background(), plainMessage("team@example.com", "Alert")); err != nil {
		t.Fatalf("Dispatch unexpected error: %v", err)
	}
	logs := captureLogs(t, slog.LevelWarn)
	msg := htmlMessage("ops@example.com", "HTML alert", "<p>Body</p>")
	msg.Attachments = []sender.Attachment{{Filename: "summary.txt", ContentBase64: base64.StdEncoding.EncodeToString([]byte("summary"))}}

	err := r.Dispatch(context.Background(), msg)

	assertEqual(t, "error", err, error(nil))
	assertEqual(t, "in-flight deliveries", r.inFlightDeliveries(), maxConcurrentMessengerDeliveries)
	assertEqual(t, "saturation warnings", strings.Count(logs.String(), `"reason":"delivery slots saturated"`), len(ops))
	assertEqual(t, "warnings logged", strings.Count(logs.String(), `"level":"WARN"`), len(ops))

	close(release)
	assertEqual(t, "drain", drainRouter(t, r), error(nil))
	for _, name := range team {
		assertEqual(t, "calls for "+name, slots.calls(name), 1)
	}
	for _, name := range slices.Sorted(maps.Keys(ops)) {
		assertEqual(t, "calls for "+name, ops.calls(name), 0)
	}
}

func TestRouter_DeliveryContext_IsDetachedFromRequest(t *testing.T) {
	requestCancelled := make(chan struct{})
	var (
		deadline time.Time
		ctxErr   error
	)
	hook := func(ctx context.Context, _ *sender.Message) error {
		<-requestCancelled
		deadline, _ = ctx.Deadline()
		ctxErr = ctx.Err()
		return nil
	}
	r := NewRouter(&config.Config{Routing: opsRouting}, newMockSender("smtp", nil), newHookedChannels(hook, "tg").senders())
	requestCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := r.Dispatch(requestCtx, plainMessage("ops@example.com", "Alert"))

	cancel()
	close(requestCancelled)
	assertEqual(t, "error", err, error(nil))
	assertEqual(t, "request context cancelled", errors.Is(requestCtx.Err(), context.Canceled), true)
	assertEqual(t, "drain", drainRouter(t, r), error(nil))
	assertEqual(t, "messenger context survives request cancellation", ctxErr, error(nil))
	remaining := time.Until(deadline)
	assertEqual(t, "detached deadline", remaining > 29*time.Second && remaining <= defaultMessengerDeliveryTimeout, true)
}

func TestRouter_Deliver_ClassifiesTimeout(t *testing.T) {
	hook := func(ctx context.Context, _ *sender.Message) error {
		<-ctx.Done()
		return ctx.Err()
	}
	channels := newHookedChannels(hook, "tg")
	r := NewRouter(&config.Config{Routing: opsRouting}, newMockSender("smtp", nil), channels.senders())
	r.messengerTimeout = 20 * time.Millisecond
	logs := captureLogs(t, slog.LevelDebug)

	err := r.Dispatch(context.Background(), plainMessage("ops@example.com", "Alert"))

	assertEqual(t, "error", err, error(nil))
	assertEqual(t, "drain", drainRouter(t, r), error(nil))
	assertEqual(t, "channel calls", channels.calls("tg"), 1)
	failure := logLine(logs.String(), `"level":"ERROR"`)
	assertEqual(t, "failure logged at error level", failure != "", true)
	assertEqual(t, "channel named", strings.Contains(failure, `"channel":"tg"`), true)
	assertEqual(t, "timeout classified", strings.Contains(failure, `"timed_out":true`), true)
	assertEqual(t, "raw error kept out of error level", strings.Contains(failure, "context deadline exceeded"), false)
}

func TestRouter_Deliver_FailureLogsAreRedacted(t *testing.T) {
	marker := "403 Forbidden for chat -1002003004005 via 192.0.2.9"
	tests := []struct {
		name       string
		level      slog.Level
		wantDetail bool
	}{
		{name: "warn level hides delivery details", level: slog.LevelWarn},
		{name: "debug level carries delivery details", level: slog.LevelDebug, wantDetail: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channels := newMockChannels("tg")
			channels.fail("tg", errors.New(marker))
			r := NewRouter(&config.Config{Routing: opsRouting}, newMockSender("smtp", nil), channels.senders())
			logs := captureLogs(t, tt.level)

			err := r.Dispatch(context.Background(), plainMessage("ops@example.com", "Alert"))

			assertEqual(t, "error", err, error(nil))
			assertEqual(t, "drain", drainRouter(t, r), error(nil))
			assertEqual(t, "channel calls", channels.calls("tg"), 1)
			failure := logLine(logs.String(), `"msg":"messenger delivery failed"`)
			assertEqual(t, "failure logged", failure != "", true)
			assertEqual(t, "channel named", strings.Contains(failure, `"channel":"tg"`), true)
			assertEqual(t, "not classified as timeout", strings.Contains(failure, `"timed_out":false`), true)
			assertEqual(t, "detail presence", strings.Contains(logs.String(), marker), tt.wantDetail)
			assertEqual(t, "host kept out of failure line", strings.Contains(failure, "192.0.2.9"), false)
			assertEqual(t, "chat id kept out of failure line", strings.Contains(failure, "-1002003004005"), false)
		})
	}
}

func TestRouter_Drain_WaitsForInFlightDeliveries(t *testing.T) {
	release := make(chan struct{})
	channels := newBlockingChannels(release, "tg", "ntfy")
	r := NewRouter(&config.Config{Routing: opsRouting}, newMockSender("smtp", nil), channels.senders())
	if err := r.Dispatch(context.Background(), plainMessage("ops@example.com", "Alert")); err != nil {
		t.Fatalf("Dispatch unexpected error: %v", err)
	}

	results := make(chan error, 1)
	go func() { results <- r.Drain(context.Background()) }()
	select {
	case err := <-results:
		t.Fatalf("Drain returned %v before deliveries finished", err)
	case <-time.After(20 * time.Millisecond):
	}

	close(release)
	select {
	case err := <-results:
		assertEqual(t, "drain", err, error(nil))
	case <-time.After(time.Second):
		t.Fatal("Drain did not return after deliveries finished")
	}
	assertEqual(t, "in-flight after drain", r.inFlightDeliveries(), 0)
	assertEqual(t, "lifecycle context released", errors.Is(r.bgCtx.Err(), context.Canceled), true)
	assertEqual(t, "tg calls", channels.calls("tg"), 1)
	assertEqual(t, "ntfy calls", channels.calls("ntfy"), 1)
}

func TestRouter_Drain_DeadlineAbortsStragglers(t *testing.T) {
	tests := []struct {
		ctxBuilder func() (context.Context, context.CancelFunc)
		name       string
	}{
		{
			ctxBuilder: func() (context.Context, context.CancelFunc) {
				return context.WithTimeout(context.Background(), 20*time.Millisecond)
			},
			name: "deadline elapses while deliveries are in flight",
		},
		{
			ctxBuilder: expiredContext,
			name:       "context already expired",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var observed error
			hook := func(ctx context.Context, _ *sender.Message) error {
				<-ctx.Done()
				observed = ctx.Err()
				return ctx.Err()
			}
			channels := newHookedChannels(hook, "tg")
			r := NewRouter(&config.Config{Routing: opsRouting}, newMockSender("smtp", nil), channels.senders())
			logs := captureLogs(t, slog.LevelDebug)
			if err := r.Dispatch(context.Background(), plainMessage("ops@example.com", "Alert")); err != nil {
				t.Fatalf("Dispatch unexpected error: %v", err)
			}
			ctx, cancel := tt.ctxBuilder()
			defer cancel()

			err := r.Drain(ctx)

			assertEqual(t, "deadline reported", errors.Is(err, context.DeadlineExceeded), true)
			assertEqual(t, "straggler cancelled", errors.Is(observed, context.Canceled), true)
			assertEqual(t, "in-flight after drain", r.inFlightDeliveries(), 0)
			warning := logLine(logs.String(), `"msg":"messenger drain deadline exceeded"`)
			assertEqual(t, "aborted count", strings.Contains(warning, `"aborted":1`), true)
			assertEqual(t, "timeout classified", strings.Contains(warning, `"timed_out":true`), true)
			assertEqual(t, "abort not logged as error", logLine(logs.String(), `"level":"ERROR"`), "")
			assertEqual(t, "abort logged at debug level", logLine(logs.String(), `"msg":"messenger delivery aborted by shutdown"`) != "", true)
		})
	}
}

func TestRouter_Drain_FinishesQuietlyWhenDeliveriesCompleteAtTheDeadline(t *testing.T) {
	logs := captureLogs(t, slog.LevelDebug)
	r := NewRouter(nil, nil, nil)
	r.mu.Lock()
	r.inFlight = 1
	r.mu.Unlock()
	r.wg.Add(1)
	drainCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	results := make(chan error, 1)
	go func() { results <- r.Drain(drainCtx) }()

	deadline := time.Now().Add(time.Second)
	for !r.isDraining() && time.Now().Before(deadline) {
		runtime.Gosched()
	}
	assertEqual(t, "draining", r.isDraining(), true)

	r.mu.Lock()
	r.inFlight = 0
	cancel()
	r.mu.Unlock()
	r.wg.Done()

	select {
	case err := <-results:
		assertEqual(t, "drain", err, error(nil))
	case <-time.After(time.Second):
		t.Fatal("Drain did not return")
	}
	assertEqual(t, "deadline warning logged", logLine(logs.String(), `"msg":"messenger drain deadline exceeded"`), "")
	assertEqual(t, "lifecycle context released", errors.Is(r.bgCtx.Err(), context.Canceled), true)
	assertEqual(t, "in-flight after drain", r.inFlightDeliveries(), 0)
}

func TestRouter_Drain_EmptyRouterIgnoresExpiredContext(t *testing.T) {
	r := NewRouter(&config.Config{Routing: opsRouting}, newMockSender("smtp", nil), newMockChannels("tg").senders())
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	assertEqual(t, "drain", r.Drain(ctx), error(nil))
	assertEqual(t, "draining", r.isDraining(), true)
	assertEqual(t, "lifecycle context released", errors.Is(r.bgCtx.Err(), context.Canceled), true)
}

func TestRouter_Drain_IsIdempotent(t *testing.T) {
	release := make(chan struct{})
	channels := newBlockingChannels(release, "tg", "ntfy")
	r := NewRouter(&config.Config{Routing: opsRouting}, newMockSender("smtp", nil), channels.senders())
	if err := r.Dispatch(context.Background(), plainMessage("ops@example.com", "Alert")); err != nil {
		t.Fatalf("Dispatch unexpected error: %v", err)
	}

	results := make(chan error, 2)
	for range 2 {
		go func() { results <- r.Drain(context.Background()) }()
	}
	select {
	case err := <-results:
		t.Fatalf("Drain returned %v before deliveries finished", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	for range 2 {
		select {
		case err := <-results:
			assertEqual(t, "concurrent drain", err, error(nil))
		case <-time.After(time.Second):
			t.Fatal("Drain did not return after deliveries finished")
		}
	}

	assertEqual(t, "repeat drain", r.Drain(context.Background()), error(nil))
	assertEqual(t, "in-flight after drain", r.inFlightDeliveries(), 0)
}

func TestRouter_DispatchConcurrentWithDrain(t *testing.T) {
	for range 200 {
		channels := newMockChannels("tg", "ntfy")
		r := NewRouter(&config.Config{Routing: opsRouting}, newMockSender("smtp", nil), channels.senders())
		start := make(chan struct{})

		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				<-start
				if err := r.Dispatch(context.Background(), plainMessage("ops@example.com", "Alert")); err != nil {
					t.Errorf("Dispatch unexpected error: %v", err)
				}
			})
		}
		wg.Go(func() {
			<-start
			if err := r.Drain(context.Background()); err != nil {
				t.Errorf("Drain unexpected error: %v", err)
			}
		})
		close(start)
		wg.Wait()
		assertEqual(t, "in-flight after concurrent drain", r.inFlightDeliveries(), 0)
	}
}

func TestRouter_EffectiveMessengerTimeout(t *testing.T) {
	tests := []struct {
		name    string
		timeout time.Duration
		want    time.Duration
	}{
		{name: "configured timeout is kept", timeout: 5 * time.Second, want: 5 * time.Second},
		{name: "zero falls back to the default", timeout: 0, want: defaultMessengerDeliveryTimeout},
		{name: "negative falls back to the default", timeout: -time.Second, want: defaultMessengerDeliveryTimeout},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewRouter(nil, nil, nil)
			r.messengerTimeout = tt.timeout

			assertEqual(t, "timeout", r.effectiveMessengerTimeout(), tt.want)
		})
	}
}

func TestRouter_Dispatch_MultiChannelHTMLPayloadsAreIndependent(t *testing.T) {
	channels := newMockChannels("tg", "ntfy", "matrix")
	cfg := &config.Config{Routing: []config.RouteGroup{
		routeGroup(
			deliveryTarget(false, "ntfy", "matrix"),
			[]config.SubjectRule{subjectRule(`(?i)order`, true, "tg", "ntfy", "matrix")},
			"sales@example.com",
		),
	}}
	r := NewRouter(cfg, newMockSender("smtp", nil), channels.senders())
	msg := htmlMessage("sales@example.com", "New order #7", "<p>Order <b>confirmed</b></p>")
	msg.CC = []string{"copy@example.com"}
	msg.Attachments = []sender.Attachment{{Filename: "data.txt", ContentBase64: base64.StdEncoding.EncodeToString([]byte("data"))}}

	err := r.Dispatch(context.Background(), msg)

	assertEqual(t, "error", err, error(nil))
	assertEqual(t, "drain", drainRouter(t, r), error(nil))

	var first *sender.Message
	for _, name := range slices.Sorted(maps.Keys(channels)) {
		mock := channels[name]
		assertEqual(t, "calls for "+name, mock.calls(), 1)
		delivered, attachments := mock.call(0)
		assertEqual(t, "attachments flag for "+name, attachments, true)
		assertEqual(t, "attachments count for "+name, len(delivered.Attachments), 2)
		assertEqual(t, "synthesized page for "+name, delivered.Attachments[1].Filename, "message.html")
		assertEqual(t, "plain text for "+name, strings.Contains(delivered.BodyText, "Order"), true)
		assertEqual(t, "html body dropped for "+name, delivered.BodyHTML, "")
		assertEqual(t, "cc cloned for "+name, slices.Equal(delivered.CC, msg.CC), true)
		if first == nil {
			first = delivered
			continue
		}
		assertEqual(t, "distinct message for "+name, delivered != first, true)
		delivered.To[0] = "mutated@example.com"
		assertEqual(t, "first payload untouched by "+name, first.To[0], "sales@example.com")
	}
	assertEqual(t, "original recipients untouched", msg.To[0], "sales@example.com")
	assertEqual(t, "original attachments untouched", len(msg.Attachments), 1)
}

func TestPrepareMessengerPayload(t *testing.T) {
	tests := []struct {
		name     string
		message  func() *sender.Message
		wantText string
		withPage bool
		wantPage bool
	}{
		{
			name: "plain body is kept while the html page is still synthesized",
			message: func() *sender.Message {
				return &sender.Message{Subject: "Mixed", BodyText: "Plain words", BodyHTML: "<p>Ignored</p>"}
			},
			withPage: true,
			wantPage: true,
			wantText: "Plain words",
		},
		{
			name:     "html body is converted and the page is synthesized on demand",
			message:  func() *sender.Message { return htmlMessage("sales@example.com", "HTML invoice", "<p>Invoice</p>") },
			withPage: true,
			wantPage: true,
			wantText: "Invoice",
		},
		{
			name:     "html body is converted without a page when no target forwards attachments",
			message:  func() *sender.Message { return htmlMessage("sales@example.com", "HTML receipt", "<p>Receipt</p>") },
			wantText: "Receipt",
		},
		{
			name: "existing html attachment suppresses the synthesized page",
			message: func() *sender.Message {
				msg := htmlMessage("sales@example.com", "HTML shipment", "<p>Shipment</p>")
				msg.Attachments = []sender.Attachment{{Filename: "existing.html", MIMEType: "text/html", ContentBase64: base64.StdEncoding.EncodeToString([]byte("existing"))}}
				return msg
			},
			withPage: true,
			wantText: "Shipment",
		},
		{
			name:     "message without bodies yields an empty payload",
			message:  func() *sender.Message { return plainMessage("sales@example.com", "Subject only") },
			withPage: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := tt.message()
			sourceAttachments := len(msg.Attachments)

			payload := prepareMessengerPayload(msg, tt.withPage)

			assertEqual(t, "body text", payload.bodyText, tt.wantText)
			assertEqual(t, "page presence", payload.hasPage, tt.wantPage)
			assertEqual(t, "source message untouched", len(msg.Attachments), sourceAttachments)
		})
	}
}

func TestRouter_ManuallyBuiltRouter_NeverPanics(t *testing.T) {
	blocking := func(ctx context.Context, _ *sender.Message) error {
		<-ctx.Done()
		return ctx.Err()
	}
	cfg := &config.Config{Routing: opsRouting}
	tests := []struct {
		drainBuilder  func() (context.Context, context.CancelFunc)
		routerBuilder func() *Router
		name          string
		wantDispatch  string
		wantDrainFail bool
	}{
		{
			name:          "bare router rejects dispatch and drains",
			routerBuilder: func() *Router { return &Router{} },
			wantDispatch:  "smtp sender is not configured",
		},
		{
			name: "manually built router delivers without a lifecycle context",
			routerBuilder: func() *Router {
				return &Router{smtpSender: newMockSender("smtp", nil), channels: newMockChannels("tg").senders(), emailToGroup: indexRouteGroups(cfg)}
			},
		},
		{
			name: "manually built router reports a drain deadline without a cancel func",
			routerBuilder: func() *Router {
				return &Router{
					smtpSender:       newMockSender("smtp", nil),
					channels:         newHookedChannels(blocking, "tg").senders(),
					emailToGroup:     indexRouteGroups(cfg),
					messengerTimeout: 20 * time.Millisecond,
				}
			},
			drainBuilder:  expiredContext,
			wantDrainFail: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			captureLogs(t, slog.LevelDebug)
			r := tt.routerBuilder()

			err := r.Dispatch(context.Background(), plainMessage("ops@example.com", "Alert"))

			if tt.wantDispatch == "" {
				assertEqual(t, "dispatch error", err, error(nil))
			} else {
				assertEqual(t, "dispatch error", err != nil && strings.Contains(err.Error(), tt.wantDispatch), true)
			}
			drain := tt.drainBuilder
			if drain == nil {
				drain = freshContext
			}
			ctx, cancel := drain()
			defer cancel()

			drainErr := r.Drain(ctx)

			if tt.wantDrainFail {
				assertEqual(t, "drain error", errors.Is(drainErr, context.DeadlineExceeded), true)
				return
			}
			assertEqual(t, "drain error", drainErr, error(nil))
			assertEqual(t, "in-flight after drain", r.inFlightDeliveries(), 0)
		})
	}
}
