package main

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
)

// kind says why a URL needs a port forwarded.
type kind string

const (
	kindServer   kind = "server"   // the URL itself points at loopback
	kindCallback kind = "callback" // a query parameter holds a loopback URL
)

// parseURL accepts only absolute http and https URLs with a host. Its errors
// never contain the URL, so they are safe to log.
func parseURL(rawURL string) (*url.URL, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, errors.New("invalid URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("only http and https URLs are accepted")
	}
	if u.Hostname() == "" {
		return nil, errors.New("URL has no host")
	}
	return u, nil
}

// neededPort returns the first loopback port that u refers to, checking u
// itself and then its query parameters in order.
func neededPort(u *url.URL) (port int, k kind, ok bool) {
	if port, ok := loopbackPort(u); ok {
		return port, kindServer, true
	}
	// url.Values would lose the parameter order.
	for param := range strings.SplitSeq(u.RawQuery, "&") {
		_, value, _ := strings.Cut(param, "=")
		value, err := url.QueryUnescape(value)
		if err != nil {
			continue
		}
		target, err := url.Parse(value)
		if err != nil {
			continue
		}
		if port, ok := loopbackPort(target); ok {
			return port, kindCallback, true
		}
	}
	return 0, "", false
}

func loopbackPort(u *url.URL) (int, bool) {
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
	default:
		return 0, false
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 || port == 80 || port == 443 {
		return 0, false
	}
	return port, true
}
