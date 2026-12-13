// Run with JSON on stdin: {"url":"https://host/v1","key":"..."}.
// Reuses one client per mode for models followed by two tiny generations.
// No credentials in arguments, redirects, prompts or response text in output.
package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

func main() {
	var config struct{ URL, Key, Model string }
	if json.NewDecoder(os.Stdin).Decode(&config) != nil {
		os.Exit(2)
	}
	u, err := url.Parse(config.URL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || config.Key == "" {
		os.Exit(2)
	}
	if config.Model == "" {
		config.Model = "gpt-6.2-sol"
	}
	var output sync.Mutex
	emit := func(mode, phase string, value any) {
		output.Lock()
		defer output.Unlock()
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"mode": mode, "phase": phase, "value": value})
	}
	var group sync.WaitGroup
	for _, mode := range []string{"default", "http1"} {
		group.Add(1)
		go func(mode string) {
			defer group.Done()
			transport := http.DefaultTransport.(*http.Transport).Clone()
			if mode == "http1" {
				transport.ForceAttemptHTTP2 = false
				transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
				transport.TLSClientConfig = &tls.Config{NextProtos: []string{"http/1.1"}, MinVersion: tls.VersionTLS12}
			}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			for _, phase := range []string{"models", "generation1", "generation2"} {
				start := time.Now()
				method, endpoint := "GET", "/models"
				var body []byte
				if phase != "models" {
					method, endpoint = "POST", "/responses"
					body, _ = json.Marshal(map[string]any{"model": config.Model, "input": "Reply exactly OK.", "max_output_tokens": 16, "stream": false})
				}
				request, _ := http.NewRequest(method, strings.TrimRight(config.URL, "/")+endpoint, bytes.NewReader(body))
				request.Header.Set("Authorization", "Bearer "+config.Key)
				request.Header.Set("Content-Type", "application/json")
				trace := &httptrace.ClientTrace{
					GotConn: func(info httptrace.GotConnInfo) { emit(mode, phase, map[string]any{"reused": info.Reused}) },
					TLSHandshakeDone: func(state tls.ConnectionState, err error) {
						emit(mode, phase, map[string]any{"alpn": state.NegotiatedProtocol, "tls_error": err != nil})
					},
				}
				request = request.WithContext(httptrace.WithClientTrace(request.Context(), trace))
				response, err := client.Do(request)
				if err != nil {
					emit(mode, phase, map[string]any{"seconds": time.Since(start).Seconds(), "transport_error": strings.ReplaceAll(err.Error(), config.Key, "[redacted]")})
					continue
				}
				data, readErr := io.ReadAll(io.LimitReader(response.Body, 1<<20))
				_ = response.Body.Close()
				var summary struct{ Status string }
				_ = json.Unmarshal(data, &summary)
				emit(mode, phase, map[string]any{"http": response.StatusCode, "protocol": response.Proto, "bytes": len(data), "response_status": summary.Status, "read_error": readErr != nil, "seconds": time.Since(start).Seconds()})
			}
		}(mode)
	}
	group.Wait()
	fmt.Println(`{"test":"trace_finished"}`)
}
