package devflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"webtyp.com/cloudflareapi"
	"webtyp.com/devflow/deployment"
	"webtyp.com/tailscale"
)

func TestProvisionHostOrchestratesCloudflareTailscaleAndSSH(t *testing.T) {
	var cfTunnel, cfIngress, cfDNS, cfWAF, cfR2 bool
	cfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ok := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": v}) }
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/accounts/acc1/cfd_tunnel":
			ok([]any{})
		case r.Method == http.MethodPost && r.URL.Path == "/accounts/acc1/cfd_tunnel":
			cfTunnel = true
			ok(map[string]any{"id": "tun-1", "name": "office-srv"})
		case r.Method == http.MethodGet && r.URL.Path == "/accounts/acc1/cfd_tunnel/tun-1/token":
			ok("cf-tunnel-secret-token")
		case r.Method == http.MethodPut && r.URL.Path == "/accounts/acc1/cfd_tunnel/tun-1/configurations":
			cfIngress = true
			ok(map[string]any{"version": 1})
		case r.Method == http.MethodGet && r.URL.Path == "/zones/z1/dns_records":
			ok([]any{})
		case r.Method == http.MethodPost && r.URL.Path == "/zones/z1/dns_records":
			cfDNS = true
			ok(map[string]any{"id": "dns-1"})
		case r.Method == http.MethodPut && r.URL.Path == "/zones/z1/rulesets/phases/http_request_firewall_custom/entrypoint":
			cfWAF = true
			ok(map[string]any{"id": "waf-1"})
		case r.Method == http.MethodGet && r.URL.Path == "/accounts/acc1/r2/buckets":
			ok(map[string]any{"buckets": []any{}})
		case r.Method == http.MethodPost && r.URL.Path == "/accounts/acc1/r2/buckets":
			cfR2 = true
			ok(map[string]any{"name": "office-backups"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer cfSrv.Close()

	var tsCreated, tsRevoked, tsExpiryDisabled bool
	tsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/tailnet/-/keys":
			tsCreated = true
			_ = json.NewEncoder(w).Encode(tailscale.AuthKey{ID: "k-ephemeral", Key: "tskey-auth-secret"})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v2/tailnet/-/keys/k-ephemeral":
			tsRevoked = true
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/tailnet/-/devices":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"devices": []tailscale.Device{{ID: "dev-9", Hostname: "office-srv", Addresses: []string{"100.64.0.9"}}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/device/dev-9/key":
			tsExpiryDisabled = true
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer tsSrv.Close()

	var gotEnv map[string]string
	var logs strings.Builder
	res, err := deployment.ProvisionHost(context.Background(), deployment.HostProvisionConfig{
		Hostname:      "office-srv",
		SSH:           "root@203.0.113.10",
		AllowLANHTTPS: true,
		Tailscale:     &tailscale.Client{Token: "ts-api", BaseURL: tsSrv.URL, HTTPClient: tsSrv.Client()},
		Cloudflare:    cloudflareapi.New("cf-api").WithBaseURL(cfSrv.URL).WithHTTPClient(cfSrv.Client()),
		AccountID:     "acc1",
		ZoneID:        "z1",
		Ingress:       []cloudflareapi.TunnelIngress{{Hostname: "app.example.com", Service: "https://app:8444"}},
		WAFRules:      []cloudflareapi.WAFRule{{Description: "Block admin", Expression: `starts_with(http.request.uri.path, "/admin")`, Action: "block"}},
		R2Bucket:      "office-backups",
		RunSSH: func(host string, env map[string]string, args []string, line func(string)) error {
			gotEnv = env
			line("→ host provisioning complete")
			return nil
		},
		Log: func(v ...any) {
			for _, x := range v {
				if s, ok := x.(string); ok {
					logs.WriteString(s)
					logs.WriteByte('\n')
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("ProvisionHost: %v", err)
	}
	if !cfTunnel || !cfIngress || !cfDNS || !cfWAF || !cfR2 {
		t.Fatalf("Cloudflare steps incomplete: tunnel=%v ingress=%v dns=%v waf=%v r2=%v", cfTunnel, cfIngress, cfDNS, cfWAF, cfR2)
	}
	if !tsCreated || !tsRevoked || !tsExpiryDisabled {
		t.Fatalf("Tailscale steps incomplete: created=%v revoked=%v expiryDisabled=%v", tsCreated, tsRevoked, tsExpiryDisabled)
	}
	if gotEnv["TAILSCALE_AUTH_KEY"] != "tskey-auth-secret" || gotEnv["TUNNEL_TOKEN"] != "cf-tunnel-secret-token" {
		t.Fatalf("remote env missing secrets: %+v", gotEnv)
	}
	if strings.Contains(logs.String(), "tskey-auth-secret") || strings.Contains(logs.String(), "cf-tunnel-secret-token") {
		t.Fatalf("secret leaked into logs:\n%s", logs.String())
	}
	if res.TunnelID != "tun-1" || res.TailscaleDeviceID != "dev-9" {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestProvisionHostRevokesTailscaleKeyOnSSHFailure(t *testing.T) {
	var tsRevoked bool
	tsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/tailnet/-/keys":
			_ = json.NewEncoder(w).Encode(tailscale.AuthKey{ID: "k-fail", Key: "tskey-auth-fail"})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v2/tailnet/-/keys/k-fail":
			tsRevoked = true
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer tsSrv.Close()

	_, err := deployment.ProvisionHost(context.Background(), deployment.HostProvisionConfig{
		Hostname:  "office-srv",
		SSH:       "root@203.0.113.10",
		Tailscale: &tailscale.Client{Token: "ts-api", BaseURL: tsSrv.URL, HTTPClient: tsSrv.Client()},
		RunSSH: func(host string, env map[string]string, args []string, line func(string)) error {
			return errors.New("ssh connection refused")
		},
	})
	if err == nil {
		t.Fatal("expected SSH error")
	}
	if !tsRevoked {
		t.Fatal("expected Tailscale one-time auth key to be revoked on SSH failure")
	}
}
