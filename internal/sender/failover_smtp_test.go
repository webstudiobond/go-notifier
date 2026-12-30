package sender

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"
)

type fakeFailoverSender struct {
	err              error
	gotMsg           *Message
	calls            int
	remainingOnEnter time.Duration
	gotAttachments   bool
	gotDeadline      bool
	blockUntilDone   bool
}

func (f *fakeFailoverSender) Name() string {
	return "fake"
}

func (f *fakeFailoverSender) Send(ctx context.Context, msg *Message, sendAttachments bool) error {
	f.calls++
	f.gotMsg = msg
	f.gotAttachments = sendAttachments
	if deadline, ok := ctx.Deadline(); ok {
		f.gotDeadline = true
		f.remainingOnEnter = time.Until(deadline)
	}
	if f.blockUntilDone {
		<-ctx.Done()
		return ctx.Err()
	}
	return f.err
}

func captureSenderLogs(t *testing.T, level slog.Level) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: level})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func TestFailoverSMTPSender_Name(t *testing.T) {
	s := NewFailoverSMTPSender(nil, nil)
	if got := s.Name(); got != smtpSenderName {
		t.Fatalf("Name() = %q, want %q", got, smtpSenderName)
	}
}

func TestFailoverSMTPSender_Preconditions(t *testing.T) {
	validMsg := &Message{To: []string{"failover@alpha.example"}, Subject: "Hi"}

	tests := []struct {
		primary   *fakeFailoverSender
		backup    *fakeFailoverSender
		msg       *Message
		name      string
		wantErr   string
		cancelCtx bool
	}{
		{
			name:    "nil primary returns error",
			backup:  &fakeFailoverSender{},
			msg:     validMsg,
			wantErr: "primary smtp sender is not configured",
		},
		{
			name:    "nil message fails fast without backup",
			primary: &fakeFailoverSender{},
			backup:  &fakeFailoverSender{},
			msg:     nil,
			wantErr: errEmptyRecipients.Error(),
		},
		{
			name:    "empty recipients fails fast without backup",
			primary: &fakeFailoverSender{},
			backup:  &fakeFailoverSender{},
			msg:     &Message{Subject: "No recipients"},
			wantErr: errEmptyRecipients.Error(),
		},
		{
			name:      "cancelled context fails fast without invoking senders",
			primary:   &fakeFailoverSender{},
			backup:    &fakeFailoverSender{},
			msg:       validMsg,
			cancelCtx: true,
			wantErr:   "smtp dispatch cancelled",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureSenderLogs(t, slog.LevelWarn)
			var primary Sender
			if tt.primary != nil {
				primary = tt.primary
			}
			var backup Sender
			if tt.backup != nil {
				backup = tt.backup
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.cancelCtx {
				cancel()
			}

			err := NewFailoverSMTPSender(primary, backup).Send(ctx, tt.msg, true)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Send() error = %v, want substring %q", err, tt.wantErr)
			}
			if tt.primary != nil && tt.primary.calls != 0 {
				t.Errorf("primary calls = %d, want 0", tt.primary.calls)
			}
			if tt.backup != nil && tt.backup.calls != 0 {
				t.Errorf("backup calls = %d, want 0", tt.backup.calls)
			}
			if logs.Len() != 0 {
				t.Errorf("expected no warn logs, got %s", logs.String())
			}
		})
	}
}

func TestFailoverSMTPSender_SinglePrimaryDelegation(t *testing.T) {
	msg := &Message{To: []string{"single@beta.example"}, Subject: "Single"}

	t.Run("success preserves full deadline", func(t *testing.T) {
		primary := &fakeFailoverSender{}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		err := NewFailoverSMTPSender(primary, nil).Send(ctx, msg, true)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if primary.calls != 1 || !primary.gotAttachments {
			t.Fatalf("unexpected primary call state: calls=%d attachments=%v", primary.calls, primary.gotAttachments)
		}
		if !primary.gotDeadline || primary.remainingOnEnter < 1500*time.Millisecond {
			t.Fatalf("expected full parent deadline, got has=%v remaining=%v", primary.gotDeadline, primary.remainingOnEnter)
		}
	})

	t.Run("failure wraps primary error", func(t *testing.T) {
		primary := &fakeFailoverSender{err: errors.New("connection refused")}

		err := NewFailoverSMTPSender(primary, nil).Send(context.Background(), msg, false)
		if err == nil || !strings.Contains(err.Error(), "primary smtp: connection refused") {
			t.Fatalf("Send() error = %v, want wrapped primary error", err)
		}
	})
}

func TestFailoverSMTPSender_PrimarySuccessSkipsBackup(t *testing.T) {
	msg := &Message{To: []string{"ok@gamma.example"}, Subject: "Primary OK"}
	primary := &fakeFailoverSender{}
	backup := &fakeFailoverSender{}

	if err := NewFailoverSMTPSender(primary, backup).Send(context.Background(), msg, true); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if primary.calls != 1 || backup.calls != 0 {
		t.Fatalf("calls primary=%d backup=%d, want 1 and 0", primary.calls, backup.calls)
	}
}

func TestFailoverSMTPSender_FailureRedactsWarnLog(t *testing.T) {
	logs := captureSenderLogs(t, slog.LevelDebug)
	detail := "550 rejected rcpt hidden@delta.example via 192.0.2.9:587"
	primary := &fakeFailoverSender{err: errors.New(detail)}
	backup := &fakeFailoverSender{}
	msg := &Message{To: []string{"order@delta.example"}, Subject: "Redaction Check"}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	if err := NewFailoverSMTPSender(primary, backup).Send(ctx, msg, true); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if primary.calls != 1 || backup.calls != 1 {
		t.Fatalf("calls primary=%d backup=%d, want 1 and 1", primary.calls, backup.calls)
	}
	if !backup.gotAttachments {
		t.Errorf("expected backup to receive sendAttachments=true")
	}
	if primary.remainingOnEnter > 120*time.Millisecond {
		t.Errorf("expected primary deadline split (~100ms), got %v", primary.remainingOnEnter)
	}
	if backup.remainingOnEnter < 120*time.Millisecond {
		t.Errorf("expected backup to keep remaining deadline, got %v", backup.remainingOnEnter)
	}

	assertRedactedWarnLog(t, logs.String(), detail)
}

func assertRedactedWarnLog(t *testing.T, output, detail string) {
	t.Helper()
	for line := range strings.SplitSeq(strings.TrimSpace(output), "\n") {
		if !strings.Contains(line, `"level":"WARN"`) {
			continue
		}
		if !strings.Contains(line, `"timed_out":false`) {
			t.Errorf("expected timed_out=false in warn log: %s", line)
		}
		if strings.Contains(line, "192.0.2.9") || strings.Contains(line, "hidden@delta.example") {
			t.Errorf("warn log leaked sensitive error details: %s", line)
		}
	}
	if !strings.Contains(output, `"level":"DEBUG"`) || !strings.Contains(output, detail) {
		t.Errorf("expected debug log with detail, got %s", output)
	}
}

func TestFailoverSMTPSender_PrimaryTimeoutSplitsBudget(t *testing.T) {
	logs := captureSenderLogs(t, slog.LevelWarn)
	primary := &fakeFailoverSender{blockUntilDone: true}
	backup := &fakeFailoverSender{}
	msg := &Message{To: []string{"timeout@epsilon.example"}, Subject: "Timeout Split"}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	if err := NewFailoverSMTPSender(primary, backup).Send(ctx, msg, false); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if primary.calls != 1 || backup.calls != 1 {
		t.Fatalf("calls primary=%d backup=%d, want 1 and 1", primary.calls, backup.calls)
	}
	if !strings.Contains(logs.String(), `"timed_out":true`) {
		t.Errorf("expected timed_out=true in warn log, got %s", logs.String())
	}
	if backup.remainingOnEnter < 50*time.Millisecond {
		t.Errorf("expected backup to retain remaining budget, got %v", backup.remainingOnEnter)
	}
}

func TestFailoverSMTPSender_ParentCancellationSkipsBackup(t *testing.T) {
	msg := &Message{To: []string{"cancel@zeta.example"}, Subject: "Cancel Skip"}

	t.Run("parent deadline exhausted skips backup", func(t *testing.T) {
		logs := captureSenderLogs(t, slog.LevelWarn)
		primary := &fakeFailoverSender{blockUntilDone: true}
		backup := &fakeFailoverSender{}

		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-10*time.Millisecond))
		defer cancel()

		err := NewFailoverSMTPSender(primary, backup).Send(ctx, msg, false)
		if err == nil {
			t.Fatal("expected error for expired parent deadline")
		}
		if backup.calls != 0 || logs.Len() != 0 {
			t.Fatalf("expected backup skipped without warn log, calls=%d logs=%s", backup.calls, logs.String())
		}
	})

	t.Run("parent cancelled during primary skips backup", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		primary := &fakeFailoverSender{blockUntilDone: true}
		backup := &fakeFailoverSender{}

		go func() {
			time.Sleep(15 * time.Millisecond)
			cancel()
		}()

		err := NewFailoverSMTPSender(primary, backup).Send(ctx, msg, false)
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected wrapped context.Canceled, got %v", err)
		}
		if backup.calls != 0 {
			t.Fatalf("backup calls = %d, want 0", backup.calls)
		}
	})
}

func TestFailoverSMTPSender_BothFailJoinsErrors(t *testing.T) {
	primary := &fakeFailoverSender{err: errors.New("primary boom")}
	backup := &fakeFailoverSender{err: errors.New("backup boom")}
	msg := &Message{To: []string{"both@eta.example"}, Subject: "Both Failed"}

	err := NewFailoverSMTPSender(primary, backup).Send(context.Background(), msg, false)
	if err == nil {
		t.Fatal("expected joined error")
	}
	if !strings.Contains(err.Error(), "primary smtp: primary boom") || !strings.Contains(err.Error(), "backup smtp: backup boom") {
		t.Fatalf("expected joined primary and backup errors, got %v", err)
	}
}

func TestFailoverSMTPSender_SplitPrimaryContextDefault(t *testing.T) {
	primaryCtx, cancel := splitPrimaryContext(context.Background())
	defer cancel()

	deadline, ok := primaryCtx.Deadline()
	if !ok {
		t.Fatal("expected default deadline when parent context has none")
	}
	remaining := time.Until(deadline)
	if remaining <= 0 || remaining > defaultPrimarySMTPTimeout+100*time.Millisecond {
		t.Fatalf("unexpected default primary timeout remaining: %v", remaining)
	}

	expiredParent, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	expiredPrimary, cancelPrimary := splitPrimaryContext(expiredParent)
	defer cancelPrimary()
	if expiredPrimary.Err() == nil {
		t.Fatal("expected expired primary context when parent deadline passed")
	}
}

func TestFailoverSMTPSender_OSDeadlineLogsTimedOut(t *testing.T) {
	logs := captureSenderLogs(t, slog.LevelWarn)
	primary := &fakeFailoverSender{err: os.ErrDeadlineExceeded}
	backup := &fakeFailoverSender{}
	msg := &Message{To: []string{"osdeadline@theta.example"}, Subject: "OS Timeout"}

	if err := NewFailoverSMTPSender(primary, backup).Send(context.Background(), msg, false); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if backup.calls != 1 {
		t.Fatalf("backup calls = %d, want 1", backup.calls)
	}
	if !strings.Contains(logs.String(), `"timed_out":true`) {
		t.Fatalf("expected timed_out=true in warn log, got %s", logs.String())
	}
}
