package funnel

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/proxy"
)

func validateProxy(value string) error {
	if value == "" {
		return nil
	}
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "socks5" && parsed.Scheme != "socks5h") || parsed.Hostname() == "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path != "" || len(value) > 2048 {
		return fmt.Errorf("Supply a SOCKS5 URL with a host and port.")
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("Supply a valid SOCKS5 port.")
	}
	if parsed.User != nil {
		password, _ := parsed.User.Password()
		if len(parsed.User.Username()) > 255 || len(password) > 255 {
			return fmt.Errorf("SOCKS5 credentials must be 255 bytes or fewer.")
		}
	}
	return nil
}

func publicProxy(value string) string {
	parsed, err := url.Parse(value)
	if err != nil || value == "" {
		return ""
	}
	parsed.User = nil
	return parsed.String()
}

func customClient(conn Connection, account CustomAccount) (*http.Client, error) {
	value := conn.ProxyURL
	if account.ProxyURL != "" {
		value = account.ProxyURL
	}
	if value == "" {
		return customHTTP, nil
	}
	if err := validateProxy(value); err != nil {
		return nil, err
	}
	parsed, _ := url.Parse(value)
	var auth *proxy.Auth
	if parsed.User != nil {
		password, _ := parsed.User.Password()
		auth = &proxy.Auth{User: parsed.User.Username(), Password: password}
	}
	dialer, err := proxy.SOCKS5("tcp", parsed.Host, auth, &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("Could not configure SOCKS5 proxy.")
	}
	contextDialer, ok := dialer.(proxy.ContextDialer)
	if !ok {
		return nil, fmt.Errorf("SOCKS5 proxy does not support cancellation.")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = contextDialer.DialContext
	return &http.Client{Transport: transport, CheckRedirect: customHTTP.CheckRedirect}, nil
}

func applyProxy(current *string, value *string, clear bool) error {
	if clear {
		*current = ""
	} else if value != nil && strings.TrimSpace(*value) != "" {
		candidate := strings.TrimSpace(*value)
		if err := validateProxy(candidate); err != nil {
			return err
		}
		*current = candidate
	}
	return nil
}
