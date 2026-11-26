package dashboard

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"messwa/internal/accounts"
	"messwa/internal/config"
	"messwa/internal/mcpserver"
	"messwa/internal/store"
	"messwa/internal/webpush"
)

const (
	maxPushEndpoint  = 2048
	maxPushKey       = 256
	maxPushUserAgent = 512
)

// pushHTTPClient overrides the HTTP client used by dashboard push handlers.
// Tests replace it to point at an httptest TLS server.
var pushHTTPClient webpush.HTTPClient

// allowPushHost overrides the push service host/port allowlist in tests so an
// httptest TLS server can receive test pushes.
var allowPushHost func(hostPort string) bool

type pushStateResp struct {
	Key     string `json:"key"`
	Devices int    `json:"devices"`
}

type pushDevicesResp struct {
	Devices int `json:"devices"`
}

type pushTestResp struct {
	Sent   int `json:"sent"`
	Pruned int `json:"pruned"`
}

func pushRoutes(mux *http.ServeMux, cfg *config.Config, srv *mcpserver.Server) {
	member := func(h http.HandlerFunc) http.Handler { return requireRole(accounts.Member, h) }
	var (
		mu     sync.Mutex
		sender *webpush.Sender
	)
	getSender := func(ctx context.Context) (*webpush.Sender, error) {
		mu.Lock()
		defer mu.Unlock()
		if sender != nil {
			return sender, nil
		}
		s, err := webpush.New(ctx, cfg.Push, srv.Store())
		if err != nil {
			return nil, err
		}
		if pushHTTPClient != nil {
			s.SetHTTPClient(pushHTTPClient)
		}
		sender = s
		return sender, nil
	}

	mux.Handle("GET /api/push", member(func(w http.ResponseWriter, r *http.Request) {
		s, err := getSender(r.Context())
		if err != nil {
			jsonError(w, "Push notifications are unavailable", http.StatusInternalServerError)
			return
		}
		n, err := srv.Store().CountPushSubscriptions(r.Context(), accounts.UserFrom(r.Context()).ID)
		if err != nil {
			jsonError(w, "Could not read push subscriptions", http.StatusInternalServerError)
			return
		}
		writeJSON(w, r, pushStateResp{Key: s.PublicKey(), Devices: n})
	}))

	mux.Handle("POST /api/push", member(func(w http.ResponseWriter, r *http.Request) {
		if srv.Store() == nil {
			jsonError(w, "Push notifications are unavailable", http.StatusInternalServerError)
			return
		}
		var in struct {
			Endpoint string `json:"endpoint"`
			Keys     struct {
				P256dh string `json:"p256dh"`
				Auth   string `json:"auth"`
			} `json:"keys"`
		}
		if !readJSON(w, r, &in) {
			return
		}
		endpoint, err := validatePushEndpoint(in.Endpoint)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		p256dh := strings.TrimSpace(in.Keys.P256dh)
		auth := strings.TrimSpace(in.Keys.Auth)
		if p256dh == "" || auth == "" {
			jsonError(w, "Push subscription keys are required", http.StatusBadRequest)
			return
		}
		if len(p256dh) > maxPushKey || len(auth) > maxPushKey || strings.ContainsAny(p256dh+auth, " \t\r\n") {
			jsonError(w, "Invalid push subscription keys", http.StatusBadRequest)
			return
		}
		ua := strings.TrimSpace(r.UserAgent())
		if len(ua) > maxPushUserAgent {
			ua = ua[:maxPushUserAgent]
		}
		uid := accounts.UserFrom(r.Context()).ID
		if err := srv.Store().UpsertPushSubscription(r.Context(), store.PushSubscription{
			UserID:    uid,
			Endpoint:  endpoint,
			P256dh:    p256dh,
			Auth:      auth,
			UserAgent: ua,
		}); err != nil {
			jsonError(w, "Could not save push subscription", http.StatusInternalServerError)
			return
		}
		n, err := srv.Store().CountPushSubscriptions(r.Context(), uid)
		if err != nil {
			jsonError(w, "Could not count push subscriptions", http.StatusInternalServerError)
			return
		}
		writeJSON(w, r, pushDevicesResp{Devices: n})
	}))

	mux.Handle("DELETE /api/push", member(func(w http.ResponseWriter, r *http.Request) {
		if srv.Store() == nil {
			jsonError(w, "Push notifications are unavailable", http.StatusInternalServerError)
			return
		}
		var in struct {
			Endpoint string `json:"endpoint"`
		}
		if !readJSON(w, r, &in) {
			return
		}
		endpoint := strings.TrimSpace(in.Endpoint)
		if endpoint == "" || len(endpoint) > maxPushEndpoint {
			jsonError(w, "Endpoint is required", http.StatusBadRequest)
			return
		}
		uid := accounts.UserFrom(r.Context()).ID
		if err := srv.Store().DeletePushSubscription(r.Context(), uid, endpoint); err != nil {
			jsonError(w, "Could not remove push subscription", http.StatusInternalServerError)
			return
		}
		n, err := srv.Store().CountPushSubscriptions(r.Context(), uid)
		if err != nil {
			jsonError(w, "Could not count push subscriptions", http.StatusInternalServerError)
			return
		}
		writeJSON(w, r, pushDevicesResp{Devices: n})
	}))

	mux.Handle("POST /api/push/test", member(func(w http.ResponseWriter, r *http.Request) {
		s, err := getSender(r.Context())
		if err != nil {
			jsonError(w, "Push notifications are unavailable", http.StatusInternalServerError)
			return
		}
		u := accounts.UserFrom(r.Context())
		badge := 0
		if srv.Scoped() || u.IsAdmin() {
			items, err := srv.Attention(r.Context(), u.ID)
			if err != nil {
				jsonError(w, "Could not load attention items", http.StatusInternalServerError)
				return
			}
			badge = len(items)
		}
		res, err := s.SendToUser(r.Context(), u.ID, webpush.Message{
			Title: "Test alert",
			Body:  "Push works on this device.",
			Tag:   "messwa-test",
			URL:   "/settings.html#notify",
			Badge: badge,
			ID:    "test",
		})
		if res.Total == 0 {
			if err != nil {
				jsonError(w, "Could not read push subscriptions", http.StatusInternalServerError)
				return
			}
			jsonError(w, "No devices have push turned on", http.StatusBadRequest)
			return
		}
		if res.Sent == 0 && res.Pruned == 0 && err != nil {
			jsonError(w, "Push delivery failed: "+err.Error(), http.StatusBadGateway)
			return
		}
		writeJSON(w, r, pushTestResp{Sent: res.Sent, Pruned: res.Pruned})
	}))
}

func validatePushEndpoint(raw string) (string, error) {
	ep := strings.TrimSpace(raw)
	if ep == "" {
		return "", errPush("Endpoint is required")
	}
	if len(ep) > maxPushEndpoint {
		return "", errPush("Endpoint is too long")
	}
	if strings.ContainsAny(ep, " \t\r\n") {
		return "", errPush("Endpoint must be a push service URL")
	}
	u, err := url.Parse(ep)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.Hostname() == "" || u.User != nil {
		return "", errPush("Endpoint must be a push service URL")
	}
	if allowPushHost != nil && allowPushHost(u.Host) {
		return ep, nil
	}
	if port := u.Port(); (port != "" && port != "443") || strings.HasSuffix(u.Host, ":") {
		return "", errPush("Endpoint must be a push service URL")
	}
	if !isAllowedPushHost(u.Hostname()) && !isGoogleFCM(u) {
		return "", errPush("Endpoint must be a push service URL")
	}
	return ep, nil
}

func isAllowedPushHost(host string) bool {
	h := strings.ToLower(host)
	switch h {
	case "fcm.googleapis.com",
		"android.googleapis.com",
		"updates.push.services.mozilla.com",
		"web.push.apple.com":
		return true
	}
	for _, suffix := range []string{
		".push.services.mozilla.com",
		".push.apple.com",
		".notify.windows.com",
		".wns.windows.com",
	} {
		if hasSubdomainSuffix(h, suffix) {
			return true
		}
	}
	return false
}

// isGoogleFCM allows Chrome's other FCM hosts, such as
// https://jmt17.google.com/fcm/send/..., only on the /fcm/ path.
func isGoogleFCM(u *url.URL) bool {
	return hasSubdomainSuffix(strings.ToLower(u.Hostname()), ".google.com") && strings.HasPrefix(u.EscapedPath(), "/fcm/")
}

func hasSubdomainSuffix(host, suffix string) bool {
	if !strings.HasSuffix(host, suffix) || len(host) <= len(suffix) {
		return false
	}
	prefix := host[:len(host)-len(suffix)]
	return !strings.HasPrefix(prefix, ".") && !strings.HasSuffix(prefix, ".")
}

type errPush string

func (e errPush) Error() string { return string(e) }
