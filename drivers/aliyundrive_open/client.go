package aliyundrive_open

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"time"
)

const apiURL = "https://openapi.alipan.com"
const fileAPI = "/adrive/v1.0/openFile/"
const hostedTokenURL = "https://api.alistgo.com/alist/ali_open/token"

var errTransport = errors.New("AliyunDriveOpen: network request failed; remote outcome may be unknown")
var safeCode = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

type apiError struct {
	Code       string
	Status     int
	RequestID  string
	RetryAfter time.Duration
}

func (e *apiError) Error() string {
	return fmt.Sprintf("AliyunDriveOpen: %s (HTTP %d, request_id=%s)", e.Code, e.Status, e.RequestID)
}

func (c *apiClient) bound(ctx context.Context) (context.Context, func()) {
	child, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.life, cancel)
	if c.life.Err() != nil {
		cancel()
	}
	return child, func() { stop(); cancel() }
}

func (c *apiClient) snapshot() Addition { c.mu.Lock(); defer c.mu.Unlock(); return c.cfg }

// Called under mu. A rotated token is retained until its durable save succeeds.
func (c *apiClient) save() error {
	if err := c.persist(c.cfg); err != nil {
		return errors.New("AliyunDriveOpen: token persistence failed; repair storage before retrying")
	}
	c.pending = false
	return nil
}

func (c *apiClient) token(ctx context.Context, rejected string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if c.pending {
		if err := c.save(); err != nil {
			return "", err
		}
	}
	if c.refreshErr != nil {
		return "", c.refreshErr
	}
	if c.cfg.AccessToken != "" && c.cfg.ExpiresAt > time.Now().Add(time.Minute).Unix() && (rejected == "" || c.cfg.AccessToken != rejected) {
		return c.cfg.AccessToken, nil
	}
	var result struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	body := map[string]interface{}{"grant_type": "refresh_token", "refresh_token": c.cfg.RefreshToken}
	address := hostedTokenURL
	if c.cfg.ClientID != "" {
		address = c.base + "/oauth/access_token"
		body["client_id"], body["client_secret"] = c.cfg.ClientID, c.cfg.ClientSecret
	}
	err := c.request(ctx, address, "", body, &result)
	if err == nil && (result.AccessToken == "" || result.RefreshToken == "" || result.ExpiresIn <= 0 || result.ExpiresIn > 365*24*3600) {
		err = errors.New("AliyunDriveOpen: invalid token response; reauthorization may be required")
	}
	if err != nil {
		// A timed out refresh may already have consumed the single-use credential.
		var rejected *apiError
		if !errors.As(err, &rejected) || rejected.Code != "TooManyRequests" || rejected.Status != http.StatusTooManyRequests {
			c.refreshErr = err
		}
		return "", err
	}
	c.cfg.AccessToken, c.cfg.RefreshToken = result.AccessToken, result.RefreshToken
	c.cfg.ExpiresAt = time.Now().Unix() + result.ExpiresIn
	c.pending = true
	if err := c.save(); err != nil {
		return "", err
	}
	return c.cfg.AccessToken, nil
}

func (c *apiClient) raw(ctx context.Context, path, token string, body interface{}, out interface{}) error {
	return c.request(ctx, c.base+path, token, body, out)
}

func (c *apiClient) request(ctx context.Context, address, token string, body interface{}, out interface{}) error {
	ctx, cancel := c.bound(ctx)
	defer cancel()
	data, err := json.Marshal(body)
	if err != nil {
		return errors.New("AliyunDriveOpen: invalid request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(data))
	if err != nil {
		return errors.New("AliyunDriveOpen: invalid API URL")
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errTransport
	}
	defer res.Body.Close()
	data, err = io.ReadAll(io.LimitReader(res.Body, 8*1024*1024+1))
	if err != nil {
		return errTransport
	}
	if len(data) > 8*1024*1024 {
		return errors.New("AliyunDriveOpen: API response too large")
	}
	var envelope struct {
		Code      string `json:"code"`
		RequestID string `json:"requestId"`
	}
	_ = json.Unmarshal(data, &envelope)
	if res.StatusCode < 200 || res.StatusCode >= 300 || envelope.Code != "" {
		if !safeCode.MatchString(envelope.Code) {
			envelope.Code = "RequestFailed"
		}
		if !safeCode.MatchString(envelope.RequestID) {
			envelope.RequestID = ""
		}
		e := &apiError{Code: envelope.Code, Status: res.StatusCode, RequestID: envelope.RequestID}
		if seconds, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && seconds > 0 {
			e.RetryAfter = time.Duration(min(seconds, 30)) * time.Second
		}
		return e
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("AliyunDriveOpen: invalid API response")
		}
	}
	return nil
}

func (c *apiClient) call(ctx context.Context, path string, body, out interface{}, readOnly bool) error {
	ctx, cancel := c.bound(ctx)
	defer cancel()
	token, err := c.token(ctx, "")
	if err != nil {
		return err
	}
	refreshed := false
	for attempt := 0; ; attempt++ {
		err = c.raw(ctx, path, token, body, out)
		if err == nil {
			return nil
		}
		var e *apiError
		if errors.As(err, &e) && (e.Code == "AccessTokenExpired" || e.Code == "AccessTokenInvalid") && !refreshed {
			token, err = c.token(ctx, token)
			if err != nil {
				return err
			}
			refreshed = true
			continue
		}
		transient := errors.Is(err, errTransport) || (e != nil && (e.Status == 429 || e.Status >= 500 || e.Code == "TooManyRequests"))
		if !readOnly || !transient || attempt >= 2 {
			return err
		}
		delay := time.Duration(1<<attempt) * 100 * time.Millisecond
		if e != nil && e.RetryAfter > delay {
			delay = e.RetryAfter
		}
		if err := wait(ctx, delay); err != nil {
			return err
		}
	}
}

func wait(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
