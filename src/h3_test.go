package main

import (
	"strings"
	"testing"
)

func TestH3SpecValidation(t *testing.T) {
	ns, err := normalizeInboundSpec(NewInboundSpec{Protocol: "naive", Port: 8445}, map[int]bool{})
	if err != nil || ns.Network != "udp" || ns.Security != "tls" {
		t.Fatalf("naive 默认应为 udp+tls，实际 %+v, err=%v", ns, err)
	}
	for name, spec := range map[string]NewInboundSpec{
		"naive+ws":      {Protocol: "naive", Network: "ws", Port: 1},
		"naive+reality": {Protocol: "naive", Security: "reality", Port: 1},
		"naive+vision":  {Protocol: "naive", Vision: true, Port: 1},
		"vless+xhttp":   {Protocol: "vless", Network: "xhttp", Port: 1},
		"hy2+xhttp":     {Protocol: "hysteria2", Network: "xhttp", Port: 1},
	} {
		if _, err := normalizeInboundSpec(spec, map[int]bool{}); err == nil {
			t.Errorf("%s 应被拒绝", name)
		}
	}
}

func TestNaiveInboundRelayConfig(t *testing.T) {
	t.Setenv("MIKU_RELAY_UPSTREAM", "")
	ib := relayInbound("naive", 8445)
	ib.TLS.CertSha256 = "abcd"
	cfg, err := buildSingBoxConfig([]*nativeInbound{ib}, nil)
	if err != nil {
		t.Fatal(err)
	}
	in := cfg["inbounds"].([]any)[0].(map[string]any)
	if in["type"] != "naive" {
		t.Fatalf("type 不对: %v", in)
	}
	if net := in["network"].([]string); len(net) != 1 || net[0] != "udp" {
		t.Fatalf("naive h3 应只开 udp: %v", in["network"])
	}
	if alpn := in["tls"].(map[string]any)["alpn"].([]string); len(alpn) != 1 || alpn[0] != "h3" {
		t.Fatalf("naive alpn 应为 h3: %v", in["tls"])
	}
	users := in["users"].([]any)
	if u := users[0].(map[string]any); u["username"] != "naive-user" || u["password"] != "0123456789abcdef" {
		t.Fatalf("naive users 不对: %v", users)
	}
	rules := cfg["route"].(map[string]any)["rules"].([]any)
	if len(rules) != 1 || rules[0].(map[string]any)["outbound"] != relayUpstreamTag {
		t.Fatalf("naive 未绑出口应走 8500 上游: %v", rules)
	}
	link := shareLink(ib, ib.Clients[0], "203.0.113.1")
	if !strings.HasPrefix(link, "naive+https://naive-user:0123456789abcdef@203.0.113.1:8445?") ||
		!strings.Contains(link, "alpn=h3") || !strings.Contains(link, "insecure=1") ||
		!strings.Contains(link, "pinSHA256=abcd") || !strings.Contains(link, "sni=example.com") {
		t.Fatalf("naive 链接不对: %s", link)
	}
}
