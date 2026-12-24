package deployment

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"webtyp.com/cloudflareapi"
	"webtyp.com/keyring"
	keyringauto "webtyp.com/keyring/auto"
	"webtyp.com/selfupdate"
	"webtyp.com/tailscale"
)

var (
	// ErrHostSSHRequired is returned when ProvisionHost is called without an SSH destination.
	ErrHostSSHRequired = errors.New("deployment: SSH destination is required to provision a host")
	// ErrHostnameRequired is returned when ProvisionHost is called without a hostname.
	ErrHostnameRequired = errors.New("deployment: Hostname is required to provision a host")
)

// HostProvisionConfig configures one-step Debian 13 server provisioning from webtyp (D1–D6, D8–D9).
type HostProvisionConfig struct {
	Hostname      string // e.g. "office-srv"
	SSH           string // e.g. "root@203.0.113.10" or "deploy@office-srv"
	AllowLANHTTPS bool   // open LAN :443 for SNI passthrough (D9)

	// Tailscale API client (D3, D8). When nil and JoinTailscale is true, opened from keyring.PersonalService.
	JoinTailscale bool
	Tailscale     *tailscale.Client

	// Cloudflare API settings (D4, D6). When Cloudflare != nil and AccountID != "", provisions tunnel/ingress/DNS/WAF/R2.
	Cloudflare *cloudflareapi.Client
	AccountID  string
	ZoneID     string
	TunnelName string
	Ingress    []cloudflareapi.TunnelIngress
	WAFRules   []cloudflareapi.WAFRule
	R2Bucket   string

	// RunSSH runs selfupdate host remotely with secret env values passed privately (never logged).
	// Nil uses `ssh -o BatchMode=yes`.
	RunSSH func(host string, env map[string]string, args []string, line func(string)) error
	Log    func(...any)
}

// HostProvisionResult summarizes the provisioned server resources.
type HostProvisionResult struct {
	Hostname           string
	TunnelID           string
	TailscaleDeviceID  string
	TailscaleAddresses []string
}

// ProvisionHost orchestrates Cloudflare API (D4, D6), Tailscale one-time auth key + key-expiry disable (D3, D8),
// and remote `selfupdate host` execution (D1, D5, D9). Secrets are never logged and the Tailscale auth key is
// always revoked when ProvisionHost returns.
func ProvisionHost(ctx context.Context, cfg HostProvisionConfig) (HostProvisionResult, error) {
	if strings.TrimSpace(cfg.Hostname) == "" {
		return HostProvisionResult{}, ErrHostnameRequired
	}
	if strings.TrimSpace(cfg.SSH) == "" {
		return HostProvisionResult{}, ErrHostSSHRequired
	}
	log := cfg.Log
	if log == nil {
		log = func(...any) {}
	}
	runSSH := cfg.RunSSH
	if runSSH == nil {
		runSSH = defaultHostSSH
	}

	res := HostProvisionResult{Hostname: strings.TrimSpace(cfg.Hostname)}
	remoteEnv := map[string]string{
		"HOST_NAME": res.Hostname,
	}
	if cfg.AllowLANHTTPS {
		remoteEnv["ALLOW_LAN_HTTPS"] = "1"
	}

	// 1. Cloudflare API: shared tunnel, ingress routes, DNS CNAMEs, WAF, R2 (D4, D6)
	if cfg.Cloudflare != nil && cfg.AccountID != "" {
		tunName := strings.TrimSpace(cfg.TunnelName)
		if tunName == "" {
			tunName = res.Hostname
		}
		log("→ Cloudflare: ensuring shared tunnel", tunName)
		tun, err := cfg.Cloudflare.EnsureTunnel(cfg.AccountID, tunName)
		if err != nil {
			return res, err
		}
		res.TunnelID = tun.ID
		remoteEnv["TUNNEL_TOKEN"] = tun.Token

		if len(cfg.Ingress) > 0 {
			log("→ Cloudflare: configuring tunnel ingress routes")
			if err := cfg.Cloudflare.EnsureTunnelIngress(cfg.AccountID, tun.ID, cfg.Ingress); err != nil {
				return res, err
			}
			if cfg.ZoneID != "" {
				for _, r := range cfg.Ingress {
					if r.Hostname == "" {
						continue
					}
					if err := cfg.Cloudflare.EnsureTunnelDNS(cfg.ZoneID, r.Hostname, tun.ID); err != nil {
						return res, err
					}
				}
			}
		}
		if cfg.ZoneID != "" && len(cfg.WAFRules) > 0 {
			log("→ Cloudflare: configuring custom WAF rules")
			if err := cfg.Cloudflare.EnsureCustomWAFRules(cfg.ZoneID, cfg.WAFRules); err != nil {
				return res, err
			}
		}
		if strings.TrimSpace(cfg.R2Bucket) != "" {
			log("→ Cloudflare: ensuring R2 bucket", cfg.R2Bucket)
			if err := cfg.Cloudflare.EnsureR2Bucket(cfg.AccountID, strings.TrimSpace(cfg.R2Bucket)); err != nil {
				return res, err
			}
		}
	}

	// 2. Tailscale API: issue single-use short-lived auth key and always revoke on exit (D3, D8)
	ts := cfg.Tailscale
	if ts == nil && cfg.JoinTailscale {
		var err error
		ts, err = tailscale.Open(keyringauto.OpenKeyring(keyring.PersonalService))
		if err != nil {
			return res, err
		}
	}
	if ts != nil {
		log("→ Tailscale: creating one-time auth key")
		key, err := ts.CreateOneTimeAuthKey(ctx, tailscale.AuthKeyOptions{
			Description:   "webtyp host " + res.Hostname,
			Preauthorized: true,
		})
		if err != nil {
			return res, err
		}
		defer func() { _ = ts.RevokeAuthKey(context.Background(), key.ID) }()
		remoteEnv["TAILSCALE_AUTH_KEY"] = key.Key
	}

	// 3. Run remote `selfupdate host` over SSH (D1, D5, D9)
	log("→ SSH: provisioning", cfg.SSH)
	args := []string{"sudo", "-n", selfupdate.BinPath, "host"}
	if strings.HasPrefix(strings.TrimSpace(cfg.SSH), "root@") {
		args = []string{selfupdate.BinPath, "host"}
	}
	if err := runSSH(cfg.SSH, remoteEnv, args, func(line string) { log(line) }); err != nil {
		return res, err
	}

	// 4. Disable Tailscale 180-day node key expiry (D3)
	if ts != nil {
		log("→ Tailscale: disabling node key expiry for", res.Hostname)
		dev, err := ts.FindDeviceByHostname(ctx, res.Hostname)
		if err != nil {
			return res, err
		}
		if err := ts.DisableDeviceKeyExpiry(ctx, dev.ID); err != nil {
			return res, err
		}
		res.TailscaleDeviceID = dev.ID
		res.TailscaleAddresses = dev.Addresses
	}

	return res, nil
}

func defaultHostSSH(host string, env map[string]string, args []string, line func(string)) error {
	// Pass env assignments over stdin to `sh -s` so secrets never appear in remote process argv or local argv.
	var script strings.Builder
	for k, v := range env {
		// Single-quote shell escaping
		escaped := strings.ReplaceAll(v, "'", `'\''`)
		fmt.Fprintf(&script, "export %s='%s'\n", k, escaped)
	}
	for i, a := range args {
		if i > 0 {
			script.WriteByte(' ')
		}
		escaped := strings.ReplaceAll(a, "'", `'\''`)
		fmt.Fprintf(&script, "'%s'", escaped)
	}
	script.WriteByte('\n')

	cmd := exec.Command("ssh", "-o", "BatchMode=yes", "--", host, "sh", "-s")
	cmd.Stdin = strings.NewReader(script.String())
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			line(sc.Text())
		}
		close(done)
	}()
	err := cmd.Wait()
	_ = pw.Close()
	<-done
	return err
}
