package cli

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/vybzai/clipbeam-cli/internal/config"
)

// testOut builds a discard-ish out with capture buffers (trace lands on stderr).
func testOut() out { return out{stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}} }

// --- seam swappers (mirror withFakeSSHClient) ---------------------------------------

func swapResolvePeer(t *testing.T, f func(string) (string, bool)) {
	t.Helper()
	prev := resolvePeer
	resolvePeer = f
	t.Cleanup(func() { resolvePeer = prev })
}

func swapProbeHealth(t *testing.T, f func(string, uint16) bool) {
	t.Helper()
	prev := probeHealth
	probeHealth = f
	t.Cleanup(func() { probeHealth = prev })
}

func swapSendToken(t *testing.T, f func() (string, error)) {
	t.Helper()
	prev := sendToken
	sendToken = f
	t.Cleanup(func() { sendToken = prev })
}

// tokenOK / tokenMissing are common sendToken stubs.
func tokenOK() (string, error)      { return "tok", nil }
func tokenMissing() (string, error) { return "", configError("no token") }

// --- hostPartOf ----------------------------------------------------------------------

func TestHostPartOf(t *testing.T) {
	cases := map[string]string{
		"user@host:22":   "host",
		"user@host":      "host",
		"host:22":        "host",
		"host":           "host",
		"100.64.0.9":     "100.64.0.9",
		"u@100.64.0.9":   "100.64.0.9",
		"  user@host  ":  "host",
		"::1":            "::1",          // >1 colon (IPv6) left intact
		"u@[fe80::1]:22": "[fe80::1]:22", // bracketed IPv6 host:port left intact (>1 colon)
	}
	for in, want := range cases {
		if got := hostPartOf(in); got != want {
			t.Errorf("hostPartOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// --- probePeerHealth -----------------------------------------------------------------

// probeAddr splits an httptest server's listener address into (host, port) for
// probePeerHealth, which takes an ip + uint16 port rather than a URL.
func probeAddr(t *testing.T, srv *httptest.Server) (string, uint16) {
	t.Helper()
	host, portStr, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("split %q: %v", srv.Listener.Addr().String(), err)
	}
	p, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("atoi %q: %v", portStr, err)
	}
	return host, uint16(p)
}

func TestProbePeerHealth(t *testing.T) {
	t.Run("ok true -> true, and carries NO token", func(t *testing.T) {
		var gotToken string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotToken = r.Header.Get("X-ClipBeam-Token")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"app":"clipbeam","version":"dev","host":"h","platform":"linux"}`))
		}))
		defer srv.Close()
		host, port := probeAddr(t, srv)
		if !probePeerHealth(host, port) {
			t.Error("probePeerHealth = false, want true for ok:true/200")
		}
		if gotToken != "" {
			t.Errorf("probe sent a token header %q, want none (the /health probe is unauthenticated)", gotToken)
		}
	})

	t.Run("ok false -> false", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"ok":false}`))
		}))
		defer srv.Close()
		host, port := probeAddr(t, srv)
		if probePeerHealth(host, port) {
			t.Error("probePeerHealth = true, want false for ok:false")
		}
	})

	t.Run("non-200 -> false", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()
		host, port := probeAddr(t, srv)
		if probePeerHealth(host, port) {
			t.Error("probePeerHealth = true, want false for HTTP 500")
		}
	})

	t.Run("connection refused -> false", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		host, port := probeAddr(t, srv)
		srv.Close() // nothing listening now
		if probePeerHealth(host, port) {
			t.Error("probePeerHealth = true, want false for a refused connection")
		}
	})

	t.Run("empty ip -> false (no dial)", func(t *testing.T) {
		if probePeerHealth("", 8787) {
			t.Error("probePeerHealth(\"\",…) = true, want false")
		}
	})
}

// --- tryTailscaleUpgrade -------------------------------------------------------------

func TestTryTailscaleUpgrade(t *testing.T) {
	cfg := config.Config{} // Port 0 -> default 8787

	t.Run("no ip -> SSH (false)", func(t *testing.T) {
		swapSendToken(t, tokenOK)
		swapProbeHealth(t, func(string, uint16) bool { return true })
		if _, ok := tryTailscaleUpgrade(testOut(), "", cfg); ok {
			t.Error("upgrade succeeded with no ip")
		}
	})

	t.Run("no token -> SSH (false), never probes", func(t *testing.T) {
		swapSendToken(t, tokenMissing)
		probed := false
		swapProbeHealth(t, func(string, uint16) bool { probed = true; return true })
		if _, ok := tryTailscaleUpgrade(testOut(), "100.64.0.9", cfg); ok {
			t.Error("upgrade succeeded with no token")
		}
		if probed {
			t.Error("probed /health despite a missing token (token gate must be checked first)")
		}
	})

	t.Run("health not ok -> SSH (false)", func(t *testing.T) {
		swapSendToken(t, tokenOK)
		swapProbeHealth(t, func(string, uint16) bool { return false })
		if _, ok := tryTailscaleUpgrade(testOut(), "100.64.0.9", cfg); ok {
			t.Error("upgrade succeeded with an unhealthy peer")
		}
	})

	t.Run("ip + token + health -> Tailscale", func(t *testing.T) {
		swapSendToken(t, tokenOK)
		var gotIP string
		var gotPort uint16
		swapProbeHealth(t, func(ip string, port uint16) bool { gotIP, gotPort = ip, port; return true })
		rt, ok := tryTailscaleUpgrade(testOut(), "100.64.0.9", cfg)
		if !ok {
			t.Fatal("upgrade failed when all gates pass")
		}
		if rt.transport != "tailscale" || rt.peerIP != "100.64.0.9" || rt.peerPort != 8787 {
			t.Errorf("rt = %+v, want tailscale/100.64.0.9/8787", rt)
		}
		if gotIP != "100.64.0.9" || gotPort != 8787 {
			t.Errorf("probed %s:%d, want 100.64.0.9:8787 (default port)", gotIP, gotPort)
		}
	})
}

// --- resolveLiteralTarget matrix -----------------------------------------------------

func TestResolveLiteralTargetTransport(t *testing.T) {
	cfg := config.Config{}
	const userHost = "deploy@198.51.100.7" // TEST-NET-2, won't match ~/.ssh/config

	t.Run("default empty: literal 100.x -> tailscale", func(t *testing.T) {
		rt, err := resolveLiteralTarget(testOut(), "100.64.0.9", cfg, "")
		if err != nil {
			t.Fatalf("err: %v", err)
		}
		if rt.transport != "tailscale" || rt.peerIP != "100.64.0.9" {
			t.Errorf("rt = %+v, want tailscale/100.64.0.9", rt)
		}
	})

	t.Run("force ssh: literal 100.x -> ssh bare host", func(t *testing.T) {
		rt, err := resolveLiteralTarget(testOut(), "100.64.0.9", cfg, transportSSH)
		if err != nil {
			t.Fatalf("err: %v", err)
		}
		if rt.transport != "ssh" {
			t.Errorf("transport = %q, want ssh", rt.transport)
		}
	})

	t.Run("force tailscale: user@host not on tailnet -> configError", func(t *testing.T) {
		swapResolvePeer(t, func(string) (string, bool) { return "", false })
		if _, err := resolveLiteralTarget(testOut(), userHost, cfg, transportTailscale); err == nil {
			t.Error("want configError forcing tailscale on a non-tailnet host")
		}
	})

	t.Run("auto: user@host not on tailnet -> ssh", func(t *testing.T) {
		swapResolvePeer(t, func(string) (string, bool) { return "", false })
		rt, err := resolveLiteralTarget(testOut(), userHost, cfg, transportAuto)
		if err != nil {
			t.Fatalf("err: %v", err)
		}
		if rt.transport != "ssh" {
			t.Errorf("transport = %q, want ssh (not on tailnet)", rt.transport)
		}
	})

	t.Run("auto: on tailnet, token, healthy -> tailscale", func(t *testing.T) {
		swapResolvePeer(t, func(string) (string, bool) { return "100.64.0.5", true })
		swapSendToken(t, tokenOK)
		swapProbeHealth(t, func(string, uint16) bool { return true })
		rt, err := resolveLiteralTarget(testOut(), userHost, cfg, transportAuto)
		if err != nil {
			t.Fatalf("err: %v", err)
		}
		if rt.transport != "tailscale" || rt.peerIP != "100.64.0.5" {
			t.Errorf("rt = %+v, want tailscale/100.64.0.5", rt)
		}
	})

	t.Run("auto: on tailnet but no token -> ssh (silent)", func(t *testing.T) {
		swapResolvePeer(t, func(string) (string, bool) { return "100.64.0.5", true })
		swapSendToken(t, tokenMissing)
		swapProbeHealth(t, func(string, uint16) bool { return true })
		rt, err := resolveLiteralTarget(testOut(), userHost, cfg, transportAuto)
		if err != nil {
			t.Fatalf("err: %v", err)
		}
		if rt.transport != "ssh" {
			t.Errorf("transport = %q, want ssh (no token -> silent downgrade)", rt.transport)
		}
	})

	t.Run("auto: on tailnet, token, unhealthy -> ssh", func(t *testing.T) {
		swapResolvePeer(t, func(string) (string, bool) { return "100.64.0.5", true })
		swapSendToken(t, tokenOK)
		swapProbeHealth(t, func(string, uint16) bool { return false })
		rt, err := resolveLiteralTarget(testOut(), userHost, cfg, transportAuto)
		if err != nil {
			t.Fatalf("err: %v", err)
		}
		if rt.transport != "ssh" {
			t.Errorf("transport = %q, want ssh (unhealthy peer)", rt.transport)
		}
	})
}

// --- resolveAliasTarget matrix -------------------------------------------------------

func TestResolveAliasTargetTransport(t *testing.T) {
	cfg := config.Config{}
	sshAlias := config.Alias{Name: "box", Transport: "ssh", SSHUser: "u", SSHHost: "box.example.invalid", RemoteBinPath: "/abs/clipbeam"}
	tsAlias := config.Alias{Name: "mac", Transport: "tailscale", PeerIP: "100.64.0.7"}

	t.Run("ssh alias, default empty -> ssh with recorded remoteBinPath", func(t *testing.T) {
		rt, err := resolveAliasTarget(testOut(), sshAlias, cfg, "")
		if err != nil {
			t.Fatalf("err: %v", err)
		}
		if rt.transport != "ssh" || rt.remoteBinPath != "/abs/clipbeam" {
			t.Errorf("rt = %+v, want ssh + /abs/clipbeam", rt)
		}
	})

	t.Run("tailscale alias, default empty -> tailscale", func(t *testing.T) {
		rt, err := resolveAliasTarget(testOut(), tsAlias, cfg, "")
		if err != nil {
			t.Fatalf("err: %v", err)
		}
		if rt.transport != "tailscale" || rt.peerIP != "100.64.0.7" {
			t.Errorf("rt = %+v, want tailscale/100.64.0.7", rt)
		}
	})

	t.Run("tailscale alias, force ssh -> configError (no SSH identity)", func(t *testing.T) {
		if _, err := resolveAliasTarget(testOut(), tsAlias, cfg, transportSSH); err == nil {
			t.Error("want configError forcing ssh on a tailscale-only alias")
		}
	})

	t.Run("ssh alias, force tailscale -> resolves PeerIP via tailnet", func(t *testing.T) {
		swapResolvePeer(t, func(string) (string, bool) { return "100.64.0.8", true })
		rt, err := resolveAliasTarget(testOut(), sshAlias, cfg, transportTailscale)
		if err != nil {
			t.Fatalf("err: %v", err)
		}
		if rt.transport != "tailscale" || rt.peerIP != "100.64.0.8" {
			t.Errorf("rt = %+v, want tailscale/100.64.0.8", rt)
		}
	})

	t.Run("ssh alias, auto, healthy -> tailscale", func(t *testing.T) {
		swapResolvePeer(t, func(string) (string, bool) { return "100.64.0.8", true })
		swapSendToken(t, tokenOK)
		swapProbeHealth(t, func(string, uint16) bool { return true })
		rt, err := resolveAliasTarget(testOut(), sshAlias, cfg, transportAuto)
		if err != nil {
			t.Fatalf("err: %v", err)
		}
		if rt.transport != "tailscale" {
			t.Errorf("transport = %q, want tailscale", rt.transport)
		}
	})

	t.Run("ssh alias, auto, unhealthy -> ssh fallback (keeps remoteBinPath)", func(t *testing.T) {
		swapResolvePeer(t, func(string) (string, bool) { return "100.64.0.8", true })
		swapSendToken(t, tokenOK)
		swapProbeHealth(t, func(string, uint16) bool { return false })
		rt, err := resolveAliasTarget(testOut(), sshAlias, cfg, transportAuto)
		if err != nil {
			t.Fatalf("err: %v", err)
		}
		if rt.transport != "ssh" || rt.remoteBinPath != "/abs/clipbeam" {
			t.Errorf("rt = %+v, want ssh fallback + /abs/clipbeam", rt)
		}
	})

	t.Run("tailscale alias, auto, unhealthy, no SSH fallback -> tailscale (defer hard error to send)", func(t *testing.T) {
		swapSendToken(t, tokenOK)
		swapProbeHealth(t, func(string, uint16) bool { return false })
		rt, err := resolveAliasTarget(testOut(), tsAlias, cfg, transportAuto)
		if err != nil {
			t.Fatalf("err: %v", err)
		}
		if rt.transport != "tailscale" || rt.peerIP != "100.64.0.7" {
			t.Errorf("rt = %+v, want tailscale/100.64.0.7 (no SSH identity to fall back to)", rt)
		}
	})
}

// --- validTransport + invalid value at the top of resolveTarget ----------------------

func TestValidTransport(t *testing.T) {
	for _, v := range []string{"", "auto", "ssh", "tailscale"} {
		if !validTransport(v) {
			t.Errorf("validTransport(%q) = false, want true", v)
		}
	}
	for _, v := range []string{"auto ", "TCP", "tailscale ", "x", "both"} {
		if validTransport(v) {
			t.Errorf("validTransport(%q) = true, want false", v)
		}
	}
}

func TestResolveTargetRejectsInvalidTransport(t *testing.T) {
	// The flag value is validated BEFORE any config/IO, so this needs no config setup.
	_, err := resolveTarget(testOut(), "deploy@198.51.100.7", "bogus")
	if err == nil || !strings.Contains(err.Error(), "transport") {
		t.Errorf("err = %v, want a usage error mentioning transport", err)
	}
}

// TestAutoResolveSurfacesSSHError locks the review fix: when an SSH-identity alias fails
// to resolve (sshErr != nil, e.g. a ProxyJump-only Host) and the Tailscale upgrade is
// unavailable, auto must surface that SSH error — the same diagnostic the unset default
// and forced --transport ssh return — NOT a masked tailscale error. A tailscale-only
// candidate (hasSSH=false) still defers to the Tailscale target.
func TestAutoResolveSurfacesSSHError(t *testing.T) {
	cfg := config.Config{}
	swapSendToken(t, tokenMissing) // make every upgrade unavailable

	t.Run("hasSSH + sshErr, upgrade unavailable -> surfaces sshErr", func(t *testing.T) {
		sentinel := configError("host sets ProxyJump")
		_, err := autoResolve(testOut(), resolvedTarget{transport: "ssh"}, true, sentinel, "100.64.0.9", cfg)
		if err == nil || !strings.Contains(err.Error(), "ProxyJump") {
			t.Errorf("err = %v, want the SSH resolution error surfaced", err)
		}
	})

	t.Run("hasSSH + no sshErr, upgrade unavailable -> ssh fallback", func(t *testing.T) {
		rt, err := autoResolve(testOut(), resolvedTarget{transport: "ssh", remoteBinPath: "/x"}, true, nil, "100.64.0.9", cfg)
		if err != nil || rt.transport != "ssh" || rt.remoteBinPath != "/x" {
			t.Errorf("rt=%+v err=%v, want the ssh fallback", rt, err)
		}
	})

	t.Run("no SSH identity, upgrade unavailable -> tailscale target (deferred hard error)", func(t *testing.T) {
		rt, err := autoResolve(testOut(), resolvedTarget{}, false, nil, "100.64.0.7", cfg)
		if err != nil || rt.transport != "tailscale" || rt.peerIP != "100.64.0.7" {
			t.Errorf("rt=%+v err=%v, want tailscale/100.64.0.7", rt, err)
		}
	})
}
