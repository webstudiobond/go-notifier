package sender

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

type retryErrReader struct{}

func (e *retryErrReader) Read(_ []byte) (int, error) {
	return 0, errors.New("read simulation error")
}

func (e *retryErrReader) Close() error {
	return nil
}

type retryErrCloser struct {
	io.Reader
}

func (e *retryErrCloser) Close() error {
	return errors.New("close simulation error")
}

var retryDelayCalls int

func mockCountingRetryDelay(_ int) time.Duration {
	retryDelayCalls++
	return time.Millisecond
}

func TestExecuteHTTPRetry_FactoryAndRetryBranches(t *testing.T) {
	t.Run("request factory error returns immediately", func(t *testing.T) {
		err := executeHTTPRetry(context.Background(), newDefaultHTTPClient(), "alpha", func() (*http.Request, error) {
			return nil, errors.New("factory boom")
		})
		if err == nil || !strings.Contains(err.Error(), "factory boom") {
			t.Fatalf("expected factory error, got %v", err)
		}
	})

	t.Run("transport retry succeeds on second attempt", func(t *testing.T) {
		calls := 0
		client := &http.Client{
			Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return nil, errors.New("temporary glitch")
				}
				return &http.Response{
					StatusCode: http.StatusCreated,
					Body:       io.NopCloser(strings.NewReader("ok")),
					Header:     make(http.Header),
				}, nil
			}),
		}

		err := executeHTTPRetry(context.Background(), client, "beta", func() (*http.Request, error) {
			return http.NewRequestWithContext(context.Background(), http.MethodPost, "https://beta.example.com", http.NoBody)
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if calls != 2 {
			t.Fatalf("calls = %d, want 2", calls)
		}
	})
}

func TestExecuteHTTPRetry_StatusPolicies(t *testing.T) {
	t.Run("permanent 4xx fails on first attempt without retrying", func(t *testing.T) {
		statuses := []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden}
		for _, status := range statuses {
			attempts := 0
			client := &http.Client{
				Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
					attempts++
					return &http.Response{
						StatusCode: status,
						Body:       io.NopCloser(strings.NewReader("rejected")),
						Header:     make(http.Header),
					}, nil
				}),
			}

			err := executeHTTPRetry(context.Background(), client, "perm", func() (*http.Request, error) {
				return http.NewRequestWithContext(context.Background(), http.MethodPost, "https://perm.example.com", http.NoBody)
			})
			if err == nil {
				t.Fatalf("status %d: expected error", status)
			}
			if attempts != 1 {
				t.Fatalf("status %d: attempts = %d, want 1", status, attempts)
			}
		}
	})

	t.Run("final failed retryable attempt does not sleep trailing retry delay", func(t *testing.T) {
		retryableStatuses := []int{http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusBadGateway}
		for _, status := range retryableStatuses {
			origDelay := retryDelay
			retryDelayCalls = 0
			retryDelay = mockCountingRetryDelay

			attempts := 0
			client := &http.Client{
				Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
					attempts++
					return &http.Response{
						StatusCode: status,
						Body:       io.NopCloser(strings.NewReader("transient")),
						Header:     make(http.Header),
					}, nil
				}),
			}

			err := executeHTTPRetry(context.Background(), client, "gamma", func() (*http.Request, error) {
				return http.NewRequestWithContext(context.Background(), http.MethodPost, "https://gamma.example.org", http.NoBody)
			})
			retryDelay = origDelay

			if err == nil {
				t.Fatalf("status %d: expected error", status)
			}
			if attempts != defaultMaxAttempts {
				t.Fatalf("status %d: attempts = %d, want %d", status, attempts, defaultMaxAttempts)
			}
			if retryDelayCalls != defaultMaxAttempts-1 {
				t.Fatalf("status %d: retryDelay calls = %d, want %d", status, retryDelayCalls, defaultMaxAttempts-1)
			}
		}
	})

	t.Run("context cancelled during retry wait", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		client := &http.Client{
			Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				cancel()
				return nil, errors.New("network outage")
			}),
		}

		err := executeHTTPRetry(ctx, client, "delta", func() (*http.Request, error) {
			return http.NewRequestWithContext(ctx, http.MethodPost, "https://delta.example.net", http.NoBody)
		})
		if err == nil || !strings.Contains(err.Error(), "context cancelled during retry") {
			t.Fatalf("expected cancellation error, got %v", err)
		}
	})

	t.Run("zero attempts returns unknown error", func(t *testing.T) {
		origMax := defaultMaxAttempts
		defaultMaxAttempts = 0
		t.Cleanup(func() { defaultMaxAttempts = origMax })

		err := executeHTTPRetry(context.Background(), newDefaultHTTPClient(), "epsilon", func() (*http.Request, error) {
			return http.NewRequestWithContext(context.Background(), http.MethodGet, "https://epsilon.example.com", http.NoBody)
		})
		if err == nil || !strings.Contains(err.Error(), "epsilon request failed with unknown error") {
			t.Fatalf("expected unknown error, got %v", err)
		}
	})
}

func TestHandleHTTPResponse_OKStatuses(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusCreated, http.StatusAccepted, http.StatusNoContent} {
		retry, err := handleHTTPResponse("zeta", &http.Response{
			StatusCode: status,
			Body:       io.NopCloser(strings.NewReader("ok")),
		}, nil)
		if err != nil || retry {
			t.Fatalf("status %d: retry=%v err=%v, want false nil", status, retry, err)
		}
	}
}

func TestHandleHTTPResponse_OK(t *testing.T) {
	t.Run("oversized 2xx body with success hook returns error and drains", func(t *testing.T) {
		oversized := bytes.Repeat([]byte("X"), maxSuccessResponseBytes+128)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(bytes.NewReader(oversized)),
		}

		retry, err := handleHTTPResponse("zeta", resp, []func([]byte) error{
			func([]byte) error { return nil },
		})
		if retry || err == nil || !strings.Contains(err.Error(), "response body exceeds") {
			t.Fatalf("retry=%v err=%v, want non-retryable size limit error", retry, err)
		}
	})

	t.Run("success hook error propagates", func(t *testing.T) {
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("payload")),
		}

		retry, err := handleHTTPResponse("eta", resp, []func([]byte) error{
			func([]byte) error {
				return errors.New("hook failure")
			},
		})
		if retry || err == nil || !strings.Contains(err.Error(), "hook failure") {
			t.Fatalf("expected non-retryable hook failure, got retry=%v err=%v", retry, err)
		}
	})

	t.Run("read error with success hook fails", func(t *testing.T) {
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Body:       &retryErrReader{},
		}

		retry, err := handleHTTPResponse("theta", resp, []func([]byte) error{
			func([]byte) error { return nil },
		})
		if retry || err == nil || !strings.Contains(err.Error(), "read theta response") {
			t.Fatalf("expected non-retryable read error, got retry=%v err=%v", retry, err)
		}
	})

	t.Run("close error on status ok fails", func(t *testing.T) {
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Body:       &retryErrCloser{Reader: strings.NewReader("ok")},
		}

		retry, err := handleHTTPResponse("iota", resp, nil)
		if retry || err == nil || !strings.Contains(err.Error(), "close iota response") {
			t.Fatalf("expected non-retryable close error, got retry=%v err=%v", retry, err)
		}
	})
}

func TestHandleHTTPResponse_Errors(t *testing.T) {
	t.Run("non ok status logs clipped body only at debug and excludes from error", func(t *testing.T) {
		logs := captureSenderLogs(t, slog.LevelDebug)
		marker := "!hiddenRoom:matrix.example.com"
		body := `{"error":"forbidden ` + marker + `"}` + strings.Repeat("Z", maxErrorResponseBytes+128)
		resp := &http.Response{
			StatusCode: http.StatusForbidden,
			Body:       io.NopCloser(strings.NewReader(body)),
		}

		retry, err := handleHTTPResponse("kappa", resp, nil)
		if retry {
			t.Fatalf("expected HTTP 403 not to be retryable")
		}
		if err == nil || err.Error() != "kappa returned status 403" {
			t.Fatalf("unexpected error: %v", err)
		}
		if strings.Contains(err.Error(), marker) {
			t.Fatalf("error leaked response body: %v", err)
		}
		if !strings.Contains(logs.String(), `"level":"DEBUG"`) || !strings.Contains(logs.String(), marker) {
			t.Fatalf("expected debug log with response body, got %s", logs.String())
		}
	})

	t.Run("non ok status handles read and close errors", func(t *testing.T) {
		logs := captureSenderLogs(t, slog.LevelDebug)
		retryRead, errResp := handleHTTPResponse("lambda", &http.Response{
			StatusCode: http.StatusInternalServerError,
			Body:       &retryErrReader{},
		}, nil)
		if !retryRead || errResp == nil || errResp.Error() != "lambda returned status 500" {
			t.Fatalf("unexpected read-err response: retry=%v err=%v", retryRead, errResp)
		}
		if !strings.Contains(logs.String(), "failed to read messenger error response") {
			t.Fatalf("expected debug read-error log, got %s", logs.String())
		}

		retryClose, closeResp := handleHTTPResponse("mu", &http.Response{
			StatusCode: http.StatusBadRequest,
			Body:       &retryErrCloser{Reader: strings.NewReader("bad")},
		}, nil)
		if retryClose || closeResp == nil || !strings.Contains(closeResp.Error(), "mu returned status 400 (close: close simulation error)") {
			t.Fatalf("unexpected close-err response: retry=%v err=%v", retryClose, closeResp)
		}
	})
}

func TestDrainResponseBody_Error(_ *testing.T) {
	drainResponseBody(&retryErrReader{})
}

func TestWaitRetryDelay_CancelledWhileWaiting(t *testing.T) {
	origDelay := retryDelay
	retryDelay = func(int) time.Duration { return time.Second }
	t.Cleanup(func() { retryDelay = origDelay })

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(15 * time.Millisecond)
		cancel()
	}()

	err := waitRetryDelay(ctx, 0)
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled while waiting, got %v", err)
	}
}
