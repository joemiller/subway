package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNeededPort(t *testing.T) {
	tests := []struct {
		name string
		url  string
		port int
		kind kind
	}{
		{"direct localhost", "http://localhost:12345/callback", 12345, kindServer},
		{"direct localhost in upper case", "http://LOCALHOST:12345/", 12345, kindServer},
		{"direct IPv4 loopback", "http://127.0.0.1:54321/auth", 54321, kindServer},
		{"direct IPv6 loopback", "http://[::1]:9999/cb", 9999, kindServer},
		{"direct wins over query", "http://localhost:1111/?next=http%3A%2F%2Flocalhost%3A2222", 1111, kindServer},
		{"direct standard port falls back to query", "http://localhost/?next=http%3A%2F%2Flocalhost%3A2222", 2222, kindCallback},
		{"redirect_uri in query", "https://login.example.com/oauth2?client_id=foo&redirect_uri=http%3A%2F%2Flocalhost%3A38947", 38947, kindCallback},
		{"IPv4 callback in query", "https://accounts.google.com/o/oauth2?callback=http%3A%2F%2F127.0.0.1%3A12345%2Fcb", 12345, kindCallback},
		{"azure cli", "https://login.microsoftonline.com/organizations/oauth2/v2.0/authorize?client_id=xxx&response_type=code&redirect_uri=http%3A%2F%2Flocalhost%3A38947&scope=https%3A%2F%2Fmanagement.core.windows.net%2F%2F.default+offline_access+openid+profile&state=xxx&claims=%7B%22access_token%22%3A+%7B%22xms_cc%22%3A+%7B%22values%22%3A+%5B%22CP1%22%5D%7D%7D%7D&prompt=select_account", 38947, kindCallback},
		{"gcloud cli", "https://accounts.google.com/o/oauth2/auth?response_type=code&client_id=xxx.apps.googleusercontent.com&redirect_uri=http%3A%2F%2Flocalhost%3A8085%2F&scope=openid+https%3A%2F%2Fwww.googleapis.com%2Fauth%2Fuserinfo.email&state=xxx&access_type=offline", 8085, kindCallback},
		{"first query match wins", "https://example.com/?z=http%3A%2F%2Flocalhost%3A9999&a=http%3A%2F%2Flocalhost%3A8888", 9999, kindCallback},
		{"bad escape does not hide later parameters", "https://example.com/?a=%zz&b=http%3A%2F%2Flocalhost%3A8888", 8888, kindCallback},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u, err := parseURL(tt.url)
			require.NoError(t, err)
			port, k, ok := neededPort(u)
			require.True(t, ok)
			assert.Equal(t, tt.port, port)
			assert.Equal(t, tt.kind, k)
		})
	}
}

func TestNeededPortNone(t *testing.T) {
	tests := map[string]string{
		"no loopback":          "https://accounts.google.com/o/oauth2",
		"remote redirect":      "https://example.com:8443/?redirect_uri=https%3A%2F%2Fexample.com%3A8443%2Fcallback",
		"callback has no port": "https://example.com/?redirect_uri=http%3A%2F%2Flocalhost%2Fpath",
		"direct has no port":   "http://localhost/path",
		"port 80":              "http://localhost:80/path",
		"port 443":             "https://localhost:443/path",
		"port 0":               "http://localhost:0/path",
		"port too large":       "http://localhost:99999/path",
		"localhost as prefix":  "http://localhost.example.com:8080/",
	}
	for name, rawURL := range tests {
		t.Run(name, func(t *testing.T) {
			u, err := parseURL(rawURL)
			require.NoError(t, err)
			_, _, ok := neededPort(u)
			assert.False(t, ok)
		})
	}
}

func TestParseURLRejects(t *testing.T) {
	tests := map[string]string{
		"empty":             "",
		"relative":          "example.com/path",
		"scheme relative":   "//example.com/path",
		"file":              "file:///etc/passwd",
		"file with host":    "file://host/etc/passwd",
		"javascript":        "javascript:alert(1)",
		"custom scheme":     "vscode://file/etc/passwd",
		"command line flag": "-a Calculator",
		"local path":        "/Applications/Calculator.app",
		"no host":           "http:///path",
		"port but no host":  "http://:8080/",
		"opaque":            "http:example.com",
		"invalid port":      "http://localhost:abc/",
		"negative port":     "http://localhost:-1/",
		"control character": "http://example.com/\x00",
	}
	for name, rawURL := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := parseURL(rawURL)
			assert.Error(t, err)
		})
	}
}
