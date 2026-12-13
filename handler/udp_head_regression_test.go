package handler

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/qist/tvgate/auth"
	"github.com/qist/tvgate/config"
	"github.com/qist/tvgate/monitor"
	"github.com/qist/tvgate/stream"
)

func multicastHeadTestState(t *testing.T) *stream.MultiChannelHub {
	t.Helper()
	oldManager := stream.GlobalMultiChannelHub
	manager := &stream.MultiChannelHub{Hubs: make(map[string]*stream.StreamHub)}
	stream.GlobalMultiChannelHub = manager
	oldAuth := auth.GlobalTokenManager
	auth.ReloadGlobalTokenManager(&config.AuthConfig{})
	config.CfgMu.Lock()
	oldIfaces := config.Cfg.Multicast.MulticastIfaces
	config.Cfg.Multicast.MulticastIfaces = []string{"head-test-no-such-default-interface"}
	config.CfgMu.Unlock()
	t.Cleanup(func() {
		stream.GlobalMultiChannelHub = oldManager
		auth.GlobalTokenManager = oldAuth
		config.CfgMu.Lock()
		config.Cfg.Multicast.MulticastIfaces = oldIfaces
		config.CfgMu.Unlock()
	})
	return manager
}

func assertNoMulticastHeadSideEffects(t *testing.T, manager *stream.MultiChannelHub, active int, total int64) {
	t.Helper()
	manager.Mu.RLock()
	count := len(manager.Hubs)
	manager.Mu.RUnlock()
	if count != 0 {
		t.Fatalf("HEAD created %d multicast hubs", count)
	}
	if got := monitor.ActiveClients.Count(); got != active {
		t.Errorf("active clients changed from %d to %d", active, got)
	}
	if got := monitor.ActiveClients.TotalCount(); got != total {
		t.Errorf("total clients changed from %d to %d", total, got)
	}
}

func TestMulticastHeadDoesNotOpenUDP(t *testing.T) {
	manager := multicastHeadTestState(t)
	active, total := monitor.ActiveClients.Count(), monitor.ActiveClients.TotalCount()
	wantHeaders := map[string]string{
		"Content-Type":             "video/mpeg",
		"Pragma":                   "no-cache",
		"Cache-Control":            "no-cache, no-store",
		"Accept-Ranges":            "none",
		"TransferMode.DLNA.ORG":    "Streaming",
		"ContentFeatures.DLNA.ORG": "DLNA.ORG_OP=01;DLNA.ORG_CI=0;DLNA.ORG_FLAGS=01700000000000000000000000000000",
	}
	for _, prefix := range []string{"/udp/", "/rtp/"} {
		for _, address := range []string{"233.252.0.251:5140", "[::ffff:233.252.0.251]:5140", "live.example.invalid:5140", "live.example.invalid.:5140"} {
			for _, query := range []string{"", "?iface=head-test-no-such-interface&fcc=true&operator=huawei"} {
				t.Run(prefix+address+query, func(t *testing.T) {
					req := httptest.NewRequest(http.MethodHead, prefix+address+query, nil)
					w := httptest.NewRecorder()
					Handler(nil).ServeHTTP(w, req)
					if w.Code != http.StatusOK || w.Body.Len() != 0 {
						t.Fatalf("HEAD returned %d (%d body bytes), want 200 with no body", w.Code, w.Body.Len())
					}
					for header, want := range wantHeaders {
						if got := w.Header().Get(header); got != want {
							t.Errorf("%s = %q, want %q", header, got, want)
						}
					}
					assertNoMulticastHeadSideEffects(t, manager, active, total)
				})
			}
		}
	}
}

func TestMulticastHeadRejectsInvalidTargets(t *testing.T) {
	manager := multicastHeadTestState(t)
	active, total := monitor.ActiveClients.Count(), monitor.ActiveClients.TotalCount()
	for _, prefix := range []string{"/udp/", "/rtp/"} {
		for _, address := range []string{
			"", "missing-port", ":5140", "233.252.0.251:", "233.252.0.251:0", "233.252.0.251:65536", "233.252.0.251:invalid",
			"127.0.0.1:5140", "0.0.0.0:5140", "255.255.255.255:5140", "233.252.0.999:5140",
			"[ff02::1]:5140", "[ff02::1%head-test]:5140", "[::1]:5140", "[ff02::gg]:5140", "233.252.0.251:5140:extra",
			"bad host:5140", "bad/host:5140", "bad%host:5140", "bad..host:5140", "-bad.host:5140", "bad-.host:5140", strings.Repeat("a", 64) + ".invalid:5140",
		} {
			t.Run(prefix+address, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodHead, "/", nil)
				req.URL.Path = prefix + address
				w := httptest.NewRecorder()
				Handler(nil).ServeHTTP(w, req)
				if w.Code != http.StatusBadRequest {
					t.Fatalf("HEAD returned %d, want 400", w.Code)
				}
				assertNoMulticastHeadSideEffects(t, manager, active, total)
			})
		}
	}
}

func TestMulticastHeadPreservesAuthenticationOrder(t *testing.T) {
	manager := multicastHeadTestState(t)
	active, total := monitor.ActiveClients.Count(), monitor.ActiveClients.TotalCount()
	const token = "multicast-head-test-token"
	for _, param := range []string{"my_token", "access_key"} {
		cfg := config.AuthConfig{
			TokensEnabled:  true,
			TokenParamName: param,
			StaticTokens:   config.StaticToken{EnableStatic: true, Token: token},
		}
		auth.ReloadGlobalTokenManager(&cfg)
		for _, prefix := range []string{"/udp/", "/rtp/"} {
			for _, tc := range []struct {
				method, address, query string
				want                   int
			}{
				{http.MethodHead, "233.252.0.251:5140", "", http.StatusForbidden},
				{http.MethodHead, "missing-port", "", http.StatusForbidden},
				{http.MethodGet, "missing-port", "", http.StatusForbidden},
				{http.MethodHead, "233.252.0.251:5140", param + "=wrong", http.StatusForbidden},
				{http.MethodHead, "missing-port", param + "=" + token, http.StatusBadRequest},
				{http.MethodGet, "missing-port", param + "=" + token, http.StatusBadRequest},
				{http.MethodHead, "233.252.0.251:5140", param + "=" + token + "&iface=head-test-no-such-interface", http.StatusOK},
				{http.MethodGet, "233.252.0.251:5140", param + "=" + token + "&iface=head-test-no-such-interface", http.StatusInternalServerError},
			} {
				t.Run(param+prefix+tc.method+tc.address+tc.query, func(t *testing.T) {
					req := httptest.NewRequest(tc.method, prefix+tc.address+"?"+tc.query, nil)
					w := httptest.NewRecorder()
					Handler(nil).ServeHTTP(w, req)
					if w.Code != tc.want {
						t.Fatalf("got %d, want %d", w.Code, tc.want)
					}
					if tc.want == http.StatusOK && (w.Body.Len() != 0 || req.URL.Query().Has(param)) {
						t.Error("authorized HEAD must return no body and remove the auth parameter")
					}
					assertNoMulticastHeadSideEffects(t, manager, active, total)
				})
			}
			if param != "my_token" {
				w := httptest.NewRecorder()
				Handler(nil).ServeHTTP(w, httptest.NewRequest(http.MethodHead, prefix+"233.252.0.251:5140?"+url.Values{"my_token": {token}}.Encode(), nil))
				if w.Code != http.StatusForbidden {
					t.Errorf("custom token parameter must preserve existing validation, got %d", w.Code)
				}
			}
		}
	}
}
