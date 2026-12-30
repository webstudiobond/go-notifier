package sender

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"
)

const (
	maxErrorResponseBytes   = 4 * 1024
	maxSuccessResponseBytes = 64 * 1024
	maxDrainResponseBytes   = 64 * 1024
)

func newSanitizedRequest(ctx context.Context, method, endpoint, label string, body io.Reader) (*http.Request, error) {
	req, err := newHTTPRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, fmt.Errorf("create %s request: %w", label, sanitizeHTTPError(err))
	}
	return req, nil
}

func isSuccessStatus(code int) bool {
	return code >= http.StatusOK && code < http.StatusMultipleChoices
}

func isRetryableStatus(code int) bool {
	return code == http.StatusRequestTimeout ||
		code == http.StatusTooManyRequests ||
		code >= http.StatusInternalServerError
}

func executeHTTPRetry(
	ctx context.Context,
	client *http.Client,
	driver string,
	reqFactory func() (*http.Request, error),
	successHooks ...func([]byte) error,
) error {
	var lastErr error
	for attempt := range defaultMaxAttempts {
		req, err := reqFactory()
		if err != nil {
			return err
		}

		var retry bool
		resp, err := client.Do(req)
		if err != nil {
			lastErr = fmt.Errorf("%s request failed: %w", driver, sanitizeHTTPError(err))
		} else {
			retry, lastErr = handleHTTPResponse(driver, resp, successHooks)
			if lastErr == nil {
				return nil
			}
			if !retry {
				return lastErr
			}
		}

		if attempt == defaultMaxAttempts-1 {
			break
		}
		if err := waitRetryDelay(ctx, attempt); err != nil {
			return err
		}
	}

	if lastErr == nil {
		return fmt.Errorf("%s request failed with unknown error", driver)
	}
	return lastErr
}

func waitRetryDelay(ctx context.Context, attempt int) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("context cancelled during retry: %w", err)
	}
	timer := time.NewTimer(retryDelay(attempt))
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return fmt.Errorf("context cancelled during retry: %w", ctx.Err())
	case <-timer.C:
		return nil
	}
}

func drainResponseBody(body io.Reader) {
	if _, err := io.CopyN(io.Discard, body, maxDrainResponseBytes); err != nil && !errors.Is(err, io.EOF) {
		slog.Debug("draining response body stopped", "error", err)
	}
}

func handleHTTPResponse(driver string, resp *http.Response, successHooks []func([]byte) error) (bool, error) {
	success := isSuccessStatus(resp.StatusCode)
	limit := maxErrorResponseBytes
	if success {
		limit = maxSuccessResponseBytes
	}

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if readErr == nil && len(body) > limit {
		drainResponseBody(resp.Body)
	}
	closeErr := resp.Body.Close()

	if success {
		return false, handleSuccessResponse(driver, body, limit, readErr, closeErr, successHooks)
	}

	clipped := body[:min(len(body), limit)]
	if readErr != nil {
		slog.Debug("failed to read messenger error response", "driver", driver, "status", resp.StatusCode, "error", readErr)
	} else {
		slog.Debug("messenger returned error response", "driver", driver, "status", resp.StatusCode, "body", string(clipped))
	}

	retry := isRetryableStatus(resp.StatusCode)
	if closeErr != nil {
		return retry, fmt.Errorf("%s returned status %d (close: %w)", driver, resp.StatusCode, closeErr)
	}
	return retry, fmt.Errorf("%s returned status %d", driver, resp.StatusCode)
}

func handleSuccessResponse(
	driver string,
	body []byte,
	limit int,
	readErr error,
	closeErr error,
	successHooks []func([]byte) error,
) error {
	if readErr != nil && len(successHooks) > 0 {
		return fmt.Errorf("read %s response: %w", driver, readErr)
	}
	if len(body) > limit && len(successHooks) > 0 {
		return fmt.Errorf("%s response body exceeds %d bytes", driver, limit)
	}
	payload := body[:min(len(body), limit)]
	for _, hook := range successHooks {
		if hookErr := hook(payload); hookErr != nil {
			return hookErr
		}
	}
	if closeErr != nil {
		return fmt.Errorf("close %s response: %w", driver, closeErr)
	}
	return nil
}
