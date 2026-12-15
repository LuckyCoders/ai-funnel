package funnel

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"image"
	"image/png"
	"net"
	"net/http/httptest"

	"github.com/gin-gonic/gin"
	"net/url"
	"testing"
)

func TestConnectionIconInlineSVG(test *testing.T) {
	svg := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 40 40"><rect width="40" height="40" rx="12" fill="#050507"/><path d="M20 3l4.7 12.3L37 20l-12.3 4.7L20 37l-4.7-12.3L3 20l12.3-4.7z" fill="#E2E8F0"/></svg>`
	origin, _ := url.Parse("https://icons.example.com")
	for _, address := range []string{
		"data:image/svg+xml," + url.PathEscape(svg),
		"data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(svg)),
	} {
		links := iconLinks([]byte(`<link rel="icon" href="`+address+`">`), origin)
		if len(links) != 1 {
			test.Fatal("inline favicon missing")
		}
		data, err := fetchIconResource(context.Background(), nil, links[0])
		if err != nil {
			test.Fatal(err)
		}
		data, err = normalizeIcon(data)
		if err != nil {
			test.Fatal(err)
		}
		decoded, err := png.Decode(bytes.NewReader(data))
		if err != nil || decoded.Bounds().Dx() != 128 {
			test.Fatal("SVG did not become a 128px PNG", err)
		}
		_, _, _, alpha := decoded.At(64, 64).RGBA()
		if alpha == 0 {
			test.Fatal("SVG raster is empty")
		}
	}
}

func TestConnectionIconNormalization(test *testing.T) {
	var raster bytes.Buffer
	if err := png.Encode(&raster, image.NewRGBA(image.Rect(0, 0, 128, 128))); err != nil {
		test.Fatal(err)
	}
	if _, err := normalizeIcon(raster.Bytes()); err != nil {
		test.Fatal(err)
	}
	container := make([]byte, 22)
	binary.LittleEndian.PutUint16(container[2:4], 1)
	binary.LittleEndian.PutUint16(container[4:6], 1)
	binary.LittleEndian.PutUint32(container[14:18], uint32(raster.Len()))
	binary.LittleEndian.PutUint32(container[18:22], 22)
	container = append(container, raster.Bytes()...)
	if _, err := normalizeIcon(container); err != nil {
		test.Fatalf("PNG-backed ICO: %v", err)
	}
	malformed := append([]byte(nil), container[:22]...)
	binary.LittleEndian.PutUint32(malformed[14:18], uint32(len(malformed)))
	binary.LittleEndian.PutUint32(malformed[18:22], 0)
	if _, err := normalizeIcon(malformed); err == nil {
		test.Fatal("self-referencing ICO accepted")
	}
	raster.Reset()
	_ = png.Encode(&raster, image.NewRGBA(image.Rect(0, 0, 16, 16)))
	for _, invalid := range [][]byte{raster.Bytes(), []byte("<svg></svg>"), []byte("not an image")} {
		if _, err := normalizeIcon(invalid); err == nil {
			test.Fatal("unsafe or undersized icon accepted")
		}
	}
	for _, address := range []string{"http://localhost/v1", "http://127.0.0.1/v1", "http://[::1]/v1"} {
		if _, err := findConnectionIcon(context.Background(), address); err == nil {
			test.Fatalf("private icon lookup: %s", address)
		}
	}
}

func TestConnectionIconRejectsSpecialNetworkDestinations(test *testing.T) {
	for _, value := range []string{"127.0.0.1", "10.0.0.1", "169.254.169.254", "100.100.100.200", "198.18.0.1", "240.0.0.1", "::1", "::ffff:127.0.0.1", "64:ff9b::a9fe:a9fe", "2001:db8::1", "fd00::1"} {
		if publicIconIP(net.ParseIP(value)) {
			test.Errorf("nonpublic destination accepted: %s", value)
		}
	}
	for _, value := range []string{"8.8.8.8", "2606:4700:4700::1111"} {
		if !publicIconIP(net.ParseIP(value)) {
			test.Errorf("public destination rejected: %s", value)
		}
	}
}

func TestConnectionIconCacheRequiresDashboardAndSurvivesRestart(test *testing.T) {
	initial, err := NewStore(test.TempDir(), "test-dashboard-secret")
	if err != nil {
		test.Fatal(err)
	}
	app := &App{store: initial}
	call := func(address, secret string) *httptest.ResponseRecorder {
		request := httptest.NewRequest("GET", address, nil)
		request.Header.Set("Authorization", "Bearer "+secret)
		writer := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(writer)
		ctx.Request = request
		app.middleware(ctx)
		return writer
	}
	var raster bytes.Buffer
	_ = png.Encode(&raster, image.NewRGBA(image.Rect(0, 0, 128, 128)))
	if err := app.store.change(func(state *diskState) error {
		connection := Connection{ID: "alpha", Provider: "custom", BaseURL: "https://127.0.0.1/v1"}
		connection.IconData, connection.IconVersion = raster.Bytes(), "version-one"
		state.Connections[connection.ID] = connection
		return nil
	}); err != nil {
		test.Fatal(err)
	}
	address := connectionIconURL(app.store.read().Connections["alpha"])
	if address != "/api/connections/alpha/icon?v=version-one" {
		test.Fatal(address)
	}
	if response := call(address, "client-one"); response.Code != 401 {
		test.Fatalf("public cache access: %d", response.Code)
	}
	if err := app.refreshConnectionIcon("alpha"); err == nil {
		test.Fatal("private icon source was accepted")
	}
	if connection := app.store.read().Connections["alpha"]; connection.IconCheckedAt == nil || connection.IconVersion != "version-one" || !bytes.Equal(connection.IconData, raster.Bytes()) {
		test.Fatal("failed refresh lost the icon or was not cached")
	}
	store, err := NewStore(app.store.dir, app.store.Admin)
	if err != nil {
		test.Fatal(err)
	}
	app.store = store
	response := call(address, app.store.Admin)
	if response.Code != 200 || !bytes.Equal(response.Body.Bytes(), raster.Bytes()) || response.Header().Get("Cache-Control") != "private, max-age=86400" {
		test.Fatalf("cached icon: %d %s", response.Code, response.Header())
	}
}
