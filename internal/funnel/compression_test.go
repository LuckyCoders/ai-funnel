package funnel

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestClaudeUpstreamCompressionKeepsTransportAndReplay(t *testing.T) {
	body := `{"model":"claude-sonnet-5-5","messages":[{"role":"user","content":"` + strings.Repeat("context ", 1024) + `"}]}`
	r, _ := http.NewRequest("POST", "https://api.anthropic.com/v1/messages", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer fixture")
	response := &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("stream"))}
	called := 0
	transport := claudeCompressionTransport{next: roundTripFunc(func(wire *http.Request) (*http.Response, error) {
		called++
		if wire.Header.Get("Content-Encoding") != "gzip" || wire.Header.Get("Authorization") != "Bearer fixture" || wire.ContentLength >= r.ContentLength {
			t.Fatal("upstream headers or compression were lost")
		}
		for i := range 2 {
			reader := wire.Body
			if i > 0 {
				reader, _ = wire.GetBody()
			}
			decoder, err := gzip.NewReader(reader)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := io.ReadAll(decoder)
			_ = decoder.Close()
			if err != nil || string(decoded) != body {
				t.Fatal("compressed request or retry changed", err)
			}
		}
		return response, nil
	})}
	got, err := transport.RoundTrip(r)
	if err != nil || got != response || called != 1 || r.Header.Get("Content-Encoding") != "" {
		t.Fatal("selected transport or original request changed", err)
	}
}

func TestCompressedInputRejectsInvalidBodies(t *testing.T) {
	for _, test := range []struct {
		encoding string
		body     []byte
		want     int
	}{
		{"gzip", []byte("not gzip"), 400},
		{"zstd", []byte("not zstd"), 400},
		{"br", []byte("unknown encoding"), 415},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/", bytes.NewReader(test.body))
		c.Request.Header.Set("Content-Encoding", test.encoding)
		_, status, err := readProviderBody(c, maxProviderBodyBytes)
		if status != test.want || err == nil {
			t.Fatalf("%s: %d, %v", test.encoding, status, err)
		}
	}
}

type repeatedBodyByte byte

func (b repeatedBodyByte) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(b)
	}
	return len(p), nil
}

func TestProviderBodySizeBoundaries(t *testing.T) {
	for _, encoding := range []string{"identity", "gzip", "zstd"} {
		for _, tc := range []struct {
			name string
			size int64
			want int
		}{
			{"above previous limit", (16 << 20) + 1, 0},
			{"at limit", defaultProviderBodyBytes, 0},
			{"over limit", defaultProviderBodyBytes + 1, http.StatusRequestEntityTooLarge},
		} {
			t.Run(encoding+"/"+tc.name, func(t *testing.T) {
				var wire io.Reader = io.LimitReader(repeatedBodyByte('x'), tc.size)
				if encoding != "identity" {
					var compressed bytes.Buffer
					var encoder io.WriteCloser
					if encoding == "gzip" {
						encoder = gzip.NewWriter(&compressed)
					} else {
						var err error
						encoder, err = zstd.NewWriter(&compressed, zstd.WithEncoderConcurrency(1))
						if err != nil {
							t.Fatal(err)
						}
					}
					if _, err := io.Copy(encoder, wire); err != nil {
						t.Fatal(err)
					}
					if err := encoder.Close(); err != nil {
						t.Fatal(err)
					}
					wire = &compressed
				}
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest("POST", "/", wire)
				c.Request.Header.Set("Content-Encoding", encoding)
				body, status, err := readProviderBody(c, defaultProviderBodyBytes)
				if status != tc.want || (err != nil) != (tc.want != 0) {
					t.Fatalf("status %d, want %d: %v", status, tc.want, err)
				}
				if tc.want == 0 && (int64(len(body)) != tc.size || body[0] != 'x' || body[len(body)-1] != 'x') {
					t.Fatal("accepted request body changed")
				}
			})
		}
	}
}

func TestProviderBodyAcceptsConfiguredLimitAbove95MiB(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	const size = (95 << 20) + 1
	c.Request = httptest.NewRequest("POST", "/", io.LimitReader(repeatedBodyByte('x'), size))
	limit := 128
	body, status, err := readProviderBody(c, (Key{MaxRequestBodyMiB: &limit}).requestBodyLimit())
	if err != nil || status != 0 || len(body) != size {
		t.Fatalf("configured large request was rejected: %d, %v", status, err)
	}
}

func TestZstdAdvertisedContentSizeUses413(t *testing.T) {
	const limit = 8 << 20
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	wire := encoder.EncodeAll(bytes.Repeat([]byte{'x'}, limit+1), nil)
	encoder.Close()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/", bytes.NewReader(wire))
	c.Request.Header.Set("Content-Encoding", "zstd")
	_, status, err := readProviderBody(c, limit)
	if status != 413 || err == nil {
		t.Fatalf("oversized zstd frame was not classified as a size error: %d, %v", status, err)
	}
}
