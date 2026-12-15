package funnel

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWidgetFrontendAssetsStayUnderWidgetPrefix(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("frontend contacted upstream") }))
	app.dist = t.TempDir()
	if err := os.Mkdir(filepath.Join(app.dist, "assets"), 0700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"index.html":        `<!doctype html><html><head><link rel="icon" href="./favicon.svg"><link rel="stylesheet" href="./assets/main.css"></head><body><script type="module" src="./assets/main.js"></script></body></html>`,
		"favicon.svg":       `<svg xmlns="http://www.w3.org/2000/svg"></svg>`,
		"assets/main.js":    `import("./widget.js");`,
		"assets/widget.js":  `export const widget = true;`,
		"assets/main.css":   `@font-face{font-family:demo;src:url(./font.woff2)}`,
		"assets/font.woff2": "font-fixture",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(app.dist, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"/widget/one", "/widget/one?mode=mini"} {
		response := keyRouteCall(app, "GET", path, "", "")
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `src="/widget/assets/main.js"`) || !strings.Contains(response.Body.String(), `href="/widget/favicon.svg"`) || !strings.Contains(response.Body.String(), `href="/widget/assets/main.css"`) {
			t.Fatalf("widget page: %d %s", response.Code, response.Body)
		}
		if response.Header().Get("Referrer-Policy") != "no-referrer" || response.Header().Get("Content-Security-Policy") == "" {
			t.Fatal("missing widget security headers")
		}
	}
	for name, body := range files {
		if name == "index.html" {
			continue
		}
		response := keyRouteCall(app, "GET", "/widget/"+name, "", "")
		if response.Code != http.StatusOK || response.Body.String() != body {
			t.Fatalf("widget asset %s: %d %s", name, response.Code, response.Body)
		}
		if response.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatal("missing asset security headers")
		}
	}
	for _, path := range []string{"/widget/one", "/widget/assets/main.js"} {
		response := keyRouteCall(app, "HEAD", path, "", "")
		if response.Code != http.StatusOK || response.Body.Len() != 0 || response.Header().Get("Content-Length") == "" {
			t.Fatalf("HEAD %s: %d %s", path, response.Code, response.Body)
		}
		response = keyRouteCall(app, "POST", path, "", "")
		if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != "GET, HEAD" {
			t.Fatalf("POST %s: %d", path, response.Code)
		}
	}
	for _, path := range []string{"/", "/usage", "/connections", "/activity"} {
		response := keyRouteCall(app, "GET", path, "", "")
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `src="/assets/main.js"`) || strings.Contains(response.Body.String(), `/widget/assets/`) {
			t.Fatalf("dashboard %s: %d %s", path, response.Code, response.Body)
		}
	}
	for _, path := range []string{"/widget/assets/missing.js", "/widget/assets/", "/widget/assets/..", "/widget/assets/main.js/data", "/widget/assets/../../admin-token", "/widget/private/state.enc"} {
		response := keyRouteCall(app, "GET", path, "", "")
		if response.Code != http.StatusNotFound && response.Code != http.StatusBadRequest {
			t.Fatalf("invalid asset %s: %d %s", path, response.Code, response.Body)
		}
		if strings.Contains(response.Body.String(), "<!doctype html>") {
			t.Fatalf("missing asset returned SPA: %s", path)
		}
	}
	if response := keyRouteCall(app, "GET", "/widget/one/data", "", ""); response.Code != http.StatusUnauthorized {
		t.Fatal("widget data became public", response.Code)
	}
}
