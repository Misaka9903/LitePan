//go:build windows

package main

import (
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

func TestSkipProxyHost(t *testing.T) {
	cases := map[string]bool{
		"":                   true,
		"localhost":          true,
		"LOCALHOST":          true,
		"127.0.0.1":          true,
		"::1":                true,
		"192.168.1.10":       true,
		"10.0.0.1":           true,
		"172.16.0.1":         true,
		"api.themoviedb.org": false,
		"192.169.1.1":        false,
		"nas":                true,
		"emby.lan":           true,
		"nas.local":          true,
		"media.home":         true,
		"::ffff:192.168.1.1": true,
		"example.com":        false,
	}
	for host, want := range cases {
		if got := skipProxyHost(host); got != want {
			t.Errorf("skipProxyHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestDynamicProxyFollowsRegistry(t *testing.T) {
	oldRead := readSystemProxy
	oldTTL := proxyCacheTTL
	defer func() { readSystemProxy = oldRead; proxyCacheTTL = oldTTL }()
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy"} {
		t.Setenv(k, "")
	}
	proxyCacheTTL = 10 * time.Millisecond

	var enabled atomic.Bool
	readSystemProxy = func() (string, string, bool) {
		if enabled.Load() {
			return "http://127.0.0.1:28541", "http://127.0.0.1:28541", true
		}
		return "", "", false
	}

	fn := dynamicProxyFunc()
	req := func(scheme, host string) *http.Request {
		return &http.Request{URL: &url.URL{Scheme: scheme, Host: host}}
	}

	if p, err := fn(req("https", "api.themoviedb.org")); err != nil || p != nil {
		t.Fatalf("代理未开启时应直连，got %v err %v", p, err)
	}
	enabled.Store(true)
	time.Sleep(2 * proxyCacheTTL)
	p, err := fn(req("https", "api.themoviedb.org"))
	if err != nil || p == nil || p.String() != "http://127.0.0.1:28541" {
		t.Fatalf("代理开启后应走代理，got %v err %v", p, err)
	}
	if p, _ := fn(req("https", "localhost")); p != nil {
		t.Fatalf("localhost 应直连，got %v", p)
	}
	enabled.Store(false)
	time.Sleep(2 * proxyCacheTTL)
	if p, _ := fn(req("https", "api.themoviedb.org")); p != nil {
		t.Fatalf("代理关闭后应直连，got %v", p)
	}
}
