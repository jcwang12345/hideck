package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/yibaiba/hideck/internal/identity"
)

type turnstileTestTransport func(*http.Request) (*http.Response, error)

func (transport turnstileTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func TestLoginTurnstileValidatesBeforeIssuingSession(t *testing.T) {
	t.Setenv("SKY_CARD_TURNSTILE_SITE_KEY", "public-fixture")
	t.Setenv("SKY_CARD_TURNSTILE_SECRET_KEY", "private-fixture")
	const host = "login.example.test"
	turnstile := loadLoginTurnstile()
	calls := 0
	turnstile.http.Transport = turnstileTestTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, turnstileSiteverifyURL, req.URL.String())
		require.Equal(t, http.MethodPost, req.Method)
		require.NoError(t, req.ParseForm())
		require.Equal(t, "private-fixture", req.PostForm.Get("secret"))
		require.Equal(t, "192.0.2.1", req.PostForm.Get("remoteip"))
		action, hostname := turnstileLoginAction, host
		var body string
		switch req.PostForm.Get("response") {
		case "wrong-host":
			hostname = "other.example.test"
		case "wrong-action":
			action = "other"
		case "expired":
			body = `{"success":false,"error-codes":["timeout-or-duplicate"]}`
		case "provider-error":
			body = `{"success":false,"error-codes":["internal-error"]}`
		}
		if body == "" {
			data, err := json.Marshal(map[string]any{"success": true, "action": action, "hostname": hostname})
			require.NoError(t, err)
			body = string(data)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	server, router, unverifiedWebToken, _ := newFullMemberAccessTestServer(t)
	server.loginTurnstile = turnstile
	enterprise, err := server.identityService.SaveEnterprise(t.Context(), "", "Turnstile test company")
	require.NoError(t, err)
	const (
		managerName     = "office-manager"
		managerPassword = "OfficeManager9!"
	)
	_, err = server.identityService.CreateUserInEnterprise(t.Context(), managerName, managerPassword,
		identity.RoleMember, enterprise.ID, identity.EnterpriseAdmin)
	require.NoError(t, err)
	configReply := httptest.NewRecorder()
	router.ServeHTTP(configReply, httptest.NewRequest(http.MethodGet, "/api/auth/login-config", nil))
	require.Equal(t, http.StatusOK, configReply.Code)
	require.JSONEq(t, `{"turnstile_site_key":"public-fixture"}`, configReply.Body.String())
	require.Equal(t, "no-store", configReply.Header().Get("Cache-Control"))

	login := func(path, client, username, password, token string) *httptest.ResponseRecorder {
		t.Helper()
		payload, err := json.Marshal(map[string]any{
			"username": username, "password": password, "client_type": client, "turnstile_token": token,
			"turnstile_verified": true,
		})
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "https://"+host+":443"+path, strings.NewReader(string(payload)))
		req.RemoteAddr = "192.0.2.1:12345"
		req.Header.Set("Content-Type", "application/json")
		reply := httptest.NewRecorder()
		router.ServeHTTP(reply, req)
		return reply
	}
	const webLogin = "/api/auth/web-login"
	for _, path := range []string{webLogin, "/api/auth/login", "/api/login"} {
		require.Equal(t, http.StatusForbidden, login(path, "web", managerName, managerPassword, "").Code)
	}
	require.Equal(t, http.StatusBadRequest, login(webLogin, "app", managerName, managerPassword, "").Code)
	require.Equal(t, http.StatusForbidden, login(webLogin, "", managerName, managerPassword, strings.Repeat("t", turnstileTokenLimit+1)).Code)
	require.Equal(t, http.StatusUnauthorized, performMemberAccessRequest(router, http.MethodGet, "/api/auth/me", unverifiedWebToken, "").Code)

	sessionToken := func(reply *httptest.ResponseRecorder) string {
		t.Helper()
		require.Equal(t, http.StatusOK, reply.Code, reply.Body.String())
		var session struct{ Token string }
		require.NoError(t, json.Unmarshal(reply.Body.Bytes(), &session))
		require.NotEmpty(t, session.Token)
		return session.Token
	}
	appToken := sessionToken(login("/api/auth/login", "app", managerName, managerPassword, ""))
	require.Equal(t, http.StatusOK, performMemberAccessRequest(router, http.MethodGet, "/api/auth/me", appToken, "").Code)
	for _, path := range []string{"/api/enterprise/users", "/api/enterprise/dashboard",
		"/api/enterprise/call-records/export", "/api/enterprise/recordings/export", "/api/admin/users",
	} {
		require.Equal(t, http.StatusForbidden, performMemberAccessRequest(router, http.MethodGet, path, appToken, "").Code, path)
	}
	for _, path := range []string{"/api/phone/history", "/api/sms/notifications", "/api/call-tasks"} {
		require.Equal(t, http.StatusServiceUnavailable, performMemberAccessRequest(router, http.MethodGet, path, appToken, "").Code, path)
	}
	adminAppToken := sessionToken(login("/api/auth/login", "app", "admin", "CorrectHorse9!", ""))
	require.Equal(t, http.StatusForbidden, performMemberAccessRequest(router, http.MethodGet, "/api/admin/users", adminAppToken, "").Code)
	require.Zero(t, calls)

	for _, token := range []string{"wrong-host", "wrong-action", "expired"} {
		reply := login(webLogin, "", managerName, managerPassword, token)
		require.Equal(t, http.StatusForbidden, reply.Code)
		require.Contains(t, reply.Body.String(), "turnstile_invalid")
	}
	require.Equal(t, http.StatusServiceUnavailable, login(webLogin, "", managerName, managerPassword, "provider-error").Code)
	require.Equal(t, http.StatusUnauthorized, login(webLogin, "", managerName, "wrong", "wrong-password-token").Code)
	webToken := sessionToken(login(webLogin, "", managerName, managerPassword, "valid"))
	require.Equal(t, http.StatusOK, performMemberAccessRequest(router, http.MethodGet, "/api/enterprise/users", webToken, "").Code)
	require.Equal(t, http.StatusOK, performMemberAccessRequest(router, http.MethodGet, "/api/auth/me", appToken, "").Code)
	require.Equal(t, 6, calls)
	require.Equal(t, http.StatusForbidden, login(webLogin, "", managerName, managerPassword, "valid").Code)
	require.Equal(t, 6, calls, "replay must be rejected even if Siteverify would still accept it")

	replacementToken := sessionToken(performMemberAccessRequest(router, http.MethodPost, "/api/settings/password", webToken,
		`{"old_password":"OfficeManager9!","new_password":"NewOfficePassword9!","confirm_password":"NewOfficePassword9!"}`))
	require.Equal(t, http.StatusOK, performMemberAccessRequest(router, http.MethodGet, "/api/enterprise/users", replacementToken, "").Code)
}

func TestLoginTurnstileConfigurationRequiresBothKeys(t *testing.T) {
	t.Setenv("SKY_CARD_TURNSTILE_SITE_KEY", "")
	t.Setenv("SKY_CARD_TURNSTILE_SECRET_KEY", "")
	require.Nil(t, loadLoginTurnstile())
	t.Setenv("SKY_CARD_TURNSTILE_SITE_KEY", "public-fixture")
	gin.SetMode(gin.TestMode)
	server := &Server{loginTurnstile: loadLoginTurnstile()}
	router := server.newRouter()
	configReply := httptest.NewRecorder()
	router.ServeHTTP(configReply, httptest.NewRequest(http.MethodGet, "/api/auth/login-config", nil))
	require.Equal(t, http.StatusServiceUnavailable, configReply.Code)
	login := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"test","password":"test"}`))
	login.Header.Set("Content-Type", "application/json")
	reply := httptest.NewRecorder()
	router.ServeHTTP(reply, login)
	require.Equal(t, http.StatusServiceUnavailable, reply.Code)
}
