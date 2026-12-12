package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	turnstileSiteverifyURL = "https://challenges.cloudflare.com/turnstile/v0/siteverify"
	turnstileLoginAction   = "login"
	turnstileTokenLimit    = 2048
	turnstileTokenLifetime = 5 * time.Minute
)

type loginTurnstile struct {
	siteKey   string
	secretKey string
	http      *http.Client

	mu          sync.Mutex
	used        map[[sha256.Size]byte]time.Time
	nextCleanup time.Time
}

func loadLoginTurnstile() *loginTurnstile {
	siteKey := strings.TrimSpace(os.Getenv("SKY_CARD_TURNSTILE_SITE_KEY"))
	secretKey := strings.TrimSpace(os.Getenv("SKY_CARD_TURNSTILE_SECRET_KEY"))
	if siteKey == "" && secretKey == "" {
		return nil
	}
	return &loginTurnstile{
		siteKey:   siteKey,
		secretKey: secretKey,
		http: &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		used: make(map[[sha256.Size]byte]time.Time),
	}
}

func (t *loginTurnstile) configured() bool {
	return t.siteKey != "" && t.secretKey != ""
}

func (s *Server) handleLoginConfig(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	siteKey := ""
	if turnstile := s.loginTurnstile; turnstile != nil {
		if !turnstile.configured() {
			abortAuthorization(c, http.StatusServiceUnavailable, "turnstile_unavailable", "人机验证服务暂不可用")
			return
		}
		siteKey = turnstile.siteKey
	}
	c.JSON(http.StatusOK, gin.H{"turnstile_site_key": siteKey})
}

func (t *loginTurnstile) verify(ctx context.Context, token, clientIP, host string) (accepted bool, err error) {
	// Siteverify's replay detection is eventually consistent. Reserve the
	// digest locally before submitting so concurrent logins cannot reuse it.
	digest := sha256.Sum256([]byte(token))
	now := time.Now()
	t.mu.Lock()
	if !now.Before(t.nextCleanup) {
		for key, expiresAt := range t.used {
			if !now.Before(expiresAt) {
				delete(t.used, key)
			}
		}
		t.nextCleanup = now.Add(time.Minute)
	}
	if expiresAt, exists := t.used[digest]; exists && now.Before(expiresAt) {
		t.mu.Unlock()
		return false, nil
	}
	t.used[digest] = now.Add(turnstileTokenLifetime)
	t.mu.Unlock()
	defer func() {
		if !accepted {
			t.mu.Lock()
			delete(t.used, digest)
			t.mu.Unlock()
		}
	}()

	values := url.Values{"secret": {t.secretKey}, "response": {token}}
	if net.ParseIP(clientIP) != nil {
		values.Set("remoteip", clientIP)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, turnstileSiteverifyURL, strings.NewReader(values.Encode()))
	if err != nil {
		return false, err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := t.http.Do(request)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false, fmt.Errorf("turnstile siteverify HTTP %d", response.StatusCode)
	}
	var result struct {
		Success  bool     `json:"success"`
		Hostname string   `json:"hostname"`
		Action   string   `json:"action"`
		Errors   []string `json:"error-codes"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 16<<10)).Decode(&result); err != nil {
		return false, err
	}
	if slices.Contains(result.Errors, "internal-error") || slices.Contains(result.Errors, "invalid-input-secret") ||
		slices.Contains(result.Errors, "missing-input-secret") {
		return false, errors.New("turnstile siteverify unavailable")
	}
	hostname, _, splitErr := net.SplitHostPort(host)
	if splitErr != nil {
		hostname = strings.Trim(host, "[]")
	}
	hostname = strings.TrimSuffix(hostname, ".")
	return result.Success && result.Action == turnstileLoginAction &&
		hostname != "" && strings.EqualFold(result.Hostname, hostname), nil
}
