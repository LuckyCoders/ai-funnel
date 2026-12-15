package funnel

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func socksFixture(test *testing.T) (string, <-chan string) {
	test.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(func() { _ = listener.Close() })
	hosts := make(chan string, 4)
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer connection.Close()
				_ = connection.SetDeadline(time.Now().Add(5 * time.Second))
				reader := bufio.NewReader(connection)
				greeting := make([]byte, 2)
				if _, err := io.ReadFull(reader, greeting); err != nil {
					return
				}
				methods := make([]byte, int(greeting[1]))
				if _, err := io.ReadFull(reader, methods); err != nil {
					return
				}
				_, _ = connection.Write([]byte{5, 2})
				if _, err := io.ReadFull(reader, greeting); err != nil {
					return
				}
				username := make([]byte, int(greeting[1]))
				if _, err := io.ReadFull(reader, username); err != nil {
					return
				}
				passwordSize, err := reader.ReadByte()
				if err != nil {
					return
				}
				password := make([]byte, int(passwordSize))
				if _, err := io.ReadFull(reader, password); err != nil {
					return
				}
				if string(username) != "fixture-user" || string(password) != "fixture-password" {
					_, _ = connection.Write([]byte{1, 1})
					return
				}
				_, _ = connection.Write([]byte{1, 0})
				header := make([]byte, 4)
				if _, err := io.ReadFull(reader, header); err != nil || header[3] != 3 {
					return
				}
				hostSize, err := reader.ReadByte()
				if err != nil {
					return
				}
				host := make([]byte, int(hostSize))
				if _, err := io.ReadFull(reader, host); err != nil {
					return
				}
				port := make([]byte, 2)
				if _, err := io.ReadFull(reader, port); err != nil || binary.BigEndian.Uint16(port) != 80 {
					return
				}
				hosts <- string(host)
				_, _ = connection.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 80})
				request, err := http.ReadRequest(reader)
				if err != nil {
					return
				}
				defer request.Body.Close()
				payload, _ := io.ReadAll(request.Body)
				body := `{"data":[{"id":"fixture-model"}]}`
				contentType := "application/json"
				if request.URL.Path == "/v1/responses" {
					body = `{"model":"common","usage":{"total_tokens":12}}`
					if strings.Contains(string(payload), `"stream":true`) {
						contentType = "text/event-stream"
						body = "data: {\"type\":\"response.completed\",\"response\":{\"model\":\"common\",\"usage\":{\"total_tokens\":12}}}\n\n"
					}
				}
				_, _ = fmt.Fprintf(connection, "HTTP/1.1 200 OK\r\nContent-Type: %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", contentType, len(body), body)
			}()
		}
	}()
	return "socks5h://fixture-user:fixture-password@" + listener.Addr().String(), hosts
}

func TestCustomSOCKSDiscoveryAccountOverrideAndRemoteDNS(test *testing.T) {
	address, hosts := socksFixture(test)
	connection := Connection{BaseURL: "http://upstream.invalid/v1", ProxyURL: address,
		CustomAccounts: []CustomAccount{{ID: "account", APIKey: "secret", Enabled: true}}}
	models, err := customModels(context.Background(), connection)
	if err != nil || len(models) != 1 || models[0] != "fixture-model" {
		test.Fatalf("SOCKS discovery: %v %v", models, err)
	}
	select {
	case host := <-hosts:
		if host != "upstream.invalid" {
			test.Fatal(host)
		}
	default:
		test.Fatal("destination hostname was not passed to SOCKS")
	}
	connection.ProxyURL = "socks5://127.0.0.1:1"
	connection.CustomAccounts[0].ProxyURL = address
	if _, err := customModels(context.Background(), connection); err != nil {
		test.Fatalf("account did not override connector proxy: %v", err)
	}
	connection.CustomAccounts[0].ProxyURL = strings.Replace(address, "fixture-password", "wrong-password", 1)
	if _, err := customModels(context.Background(), connection); err == nil {
		test.Fatal("invalid proxy credentials accepted")
	}
	if strings.Contains(publicProxy(address), "fixture-") {
		test.Fatal("public proxy address exposed credentials")
	}
}

func TestCustomSOCKSFailureNeverFallsBackDirect(test *testing.T) {
	var directCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) { directCalls.Add(1) }))
	defer upstream.Close()
	connection := Connection{BaseURL: upstream.URL, ProxyURL: "socks5://127.0.0.1:1", CustomAccounts: []CustomAccount{{APIKey: "secret", Enabled: true}}}
	if _, err := customModels(context.Background(), connection); err == nil || directCalls.Load() != 0 {
		test.Fatalf("failed proxy fell back to direct: %v, calls %d", err, directCalls.Load())
	}
}

func TestCustomSOCKSRejectedAuthenticationDoesNotLeaveUnknownBudget(test *testing.T) {
	for _, limited := range []bool{false, true} {
		test.Run(fmt.Sprint(limited), func(test *testing.T) {
			address, _ := socksFixture(test)
			app := keyRouteFixture(test, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { test.Error("request bypassed proxy") }))
			if err := app.store.change(func(state *diskState) error {
				connection := state.Connections["alpha"]
				connection.BaseURL = "http://upstream.invalid/v1"
				connection.ProxyURL = strings.Replace(address, "fixture-password", "wrong-password", 1)
				state.Connections[connection.ID] = connection
				key := state.Keys["one"]
				key.Grants = []Grant{{ConnectionID: connection.ID}}
				if limited {
					limit := int64(10000)
					key.DailyTokenLimit = &limit
				}
				state.Keys[key.ID] = key
				return nil
			}); err != nil {
				test.Fatal(err)
			}
			response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common","max_output_tokens":1}`)
			if response.Code != 502 {
				test.Fatal(response.Code, response.Body)
			}
			state := app.store.read()
			if len(state.KeyBudgetReservations) != 0 {
				test.Fatal("proxy rejection retained an uncertain budget", state.KeyBudgetReservations)
			}
			for _, admission := range state.KeyBudgetAdmissions {
				if !admission.Settled {
					test.Fatal("pre-dispatch failure was not settled", admission)
				}
			}
		})
	}
}

func TestCustomSOCKSInferenceAndSSE(test *testing.T) {
	address, hosts := socksFixture(test)
	app := keyRouteFixture(test, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) { test.Error("inference bypassed proxy") }))
	if err := app.store.change(func(state *diskState) error {
		connection := state.Connections["alpha"]
		connection.BaseURL, connection.ProxyURL = "http://upstream.invalid/v1", address
		state.Connections[connection.ID] = connection
		key := state.Keys["one"]
		key.Grants = []Grant{{ConnectionID: connection.ID}}
		state.Keys[key.ID] = key
		return nil
	}); err != nil {
		test.Fatal(err)
	}
	for _, payload := range []string{`{"model":"common"}`, `{"model":"common","stream":true}`} {
		response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", payload)
		if response.Code != 200 || !strings.Contains(response.Body.String(), `"total_tokens":12`) {
			test.Fatalf("proxied inference: %d %s", response.Code, response.Body)
		}
		select {
		case host := <-hosts:
			if host != "upstream.invalid" {
				test.Fatal(host)
			}
		default:
			test.Fatal("inference missed SOCKS")
		}
	}
	if usage := app.store.read().KeyUsage["one"]; usage.Tokens.Total != 24 || usage.Requests != 2 {
		test.Fatalf("proxied telemetry: %+v", usage)
	}
}
