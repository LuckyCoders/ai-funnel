package funnel

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"github.com/srwiley/oksvg"
	"github.com/srwiley/rasterx"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/publicsuffix"
)

var iconBlockedNetworks = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
}

func publicIconIP(value net.IP) bool {
	if !value.IsGlobalUnicast() || value.IsPrivate() || value.IsLoopback() || value.IsLinkLocalUnicast() {
		return false
	}
	address, ok := netip.AddrFromSlice(value)
	if !ok {
		return false
	}
	address = address.Unmap()
	for _, network := range iconBlockedNetworks {
		if network.Contains(address) {
			return false
		}
	}
	return true
}

func connectionIconURL(conn Connection) string {
	if len(conn.IconData) == 0 {
		return ""
	}
	return "/api/connections/" + conn.ID + "/icon?v=" + conn.IconVersion
}

func (a *App) refreshConnectionIcon(id string) error {
	conn, ok := a.store.read().Connections[id]
	if !ok || !conn.isCustom() {
		return fmt.Errorf("connection unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	checkedAt := now()
	icon, lookupErr := a.findConnectionIcon(ctx, conn.BaseURL)
	err := a.store.change(func(state *diskState) error {
		current, ok := state.Connections[id]
		if !ok || current.BaseURL != conn.BaseURL || current.IconVersion != conn.IconVersion ||
			(current.IconCheckedAt != nil && current.IconCheckedAt.After(checkedAt)) {
			return fmt.Errorf("connection changed during icon refresh")
		}
		current.IconCheckedAt = &checkedAt
		if lookupErr == nil {
			current.IconData = icon
			current.IconVersion = token()[:16]
		}
		state.Connections[id] = current
		return nil
	})
	if err != nil {
		return err
	}
	return lookupErr
}

func (a *App) findConnectionIcon(ctx context.Context, baseURL string) ([]byte, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return nil, err
	}
	host := parsed.Hostname()
	if net.ParseIP(host) != nil || !strings.Contains(host, ".") {
		return nil, fmt.Errorf("icon source must be a public domain")
	}
	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(addresses) == 0 {
		return nil, fmt.Errorf("icon host unavailable")
	}
	for _, address := range addresses {
		if !publicIconIP(address.IP) {
			return nil, fmt.Errorf("icon source must be public")
		}
	}
	domains := []string{host}
	if root, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil && root != host {
		domains = append(domains, root)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		hostname, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		addresses, err := net.DefaultResolver.LookupIPAddr(ctx, hostname)
		if err != nil || len(addresses) == 0 {
			return nil, fmt.Errorf("icon host unavailable")
		}
		for _, address := range addresses {
			if !publicIconIP(address.IP) {
				return nil, fmt.Errorf("icon host must be public")
			}
		}
		dialer := net.Dialer{Timeout: 4 * time.Second}
		return dialer.DialContext(ctx, network, net.JoinHostPort(addresses[0].IP.String(), port))
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second, CheckRedirect: func(request *http.Request, via []*http.Request) error {
		if len(via) >= 4 || request.URL.Scheme != "https" || request.URL.User != nil {
			return fmt.Errorf("icon redirect rejected")
		}
		return nil
	}}
	return a.lookupDomainIcons(ctx, client, domains)
}

func (a *App) lookupDomainIcons(ctx context.Context, client *http.Client, domains []string) ([]byte, error) {
	for _, domain := range domains {
		domainCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		origin := &url.URL{Scheme: "https", Host: domain}
		candidates := []string{}
		if page, err := fetchIconResource(domainCtx, client, origin.String()); err == nil {
			candidates = iconLinks(page, origin)
		}
		candidates = append(candidates, origin.String()+"/favicon.ico", origin.String()+"/apple-touch-icon.png")
		for _, candidate := range candidates {
			data, err := fetchIconResource(domainCtx, client, candidate)
			if err == nil {
				if icon, err := normalizeIcon(data); err == nil {
					cancel()
					return icon, nil
				}
			}
		}
		cancel()
	}
	if a.GoogleIconFallback {
		for _, domain := range domains {
			endpoint := "https://www.google.com/s2/favicons?sz=128&alt=404&domain=" + url.QueryEscape(domain)
			if data, err := fetchIconResource(ctx, client, endpoint); err == nil {
				if icon, err := normalizeIcon(data); err == nil {
					return icon, nil
				}
			}
		}
	}
	return nil, fmt.Errorf("no suitable icon found")
}

func fetchIconResource(ctx context.Context, client *http.Client, address string) ([]byte, error) {
	if strings.HasPrefix(address, "data:") {
		header, payload, ok := strings.Cut(address, ",")
		if !ok || len(address) > 2<<20 || !strings.HasPrefix(header, "data:image/") {
			return nil, fmt.Errorf("invalid inline icon")
		}
		if strings.HasSuffix(header, ";base64") {
			return base64.StdEncoding.DecodeString(payload)
		}
		decoded, err := url.PathUnescape(payload)
		return []byte(decoded), err
	}
	parsed, err := url.Parse(address)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Hostname() == "" {
		return nil, fmt.Errorf("invalid icon address")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return nil, fmt.Errorf("icon unavailable")
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, (2<<20)+1))
	if err != nil || len(data) > 2<<20 {
		return nil, fmt.Errorf("icon resource too large")
	}
	return data, nil
}

func iconLinks(page []byte, origin *url.URL) []string {
	type candidate struct {
		address string
		size    int
	}
	var candidates []candidate
	tokenizer := html.NewTokenizer(bytes.NewReader(page))
	for {
		kind := tokenizer.Next()
		if kind == html.ErrorToken {
			break
		}
		if kind != html.StartTagToken && kind != html.SelfClosingTagToken {
			continue
		}
		tag := tokenizer.Token()
		if tag.Data != "link" {
			continue
		}
		attributes := map[string]string{}
		for _, attribute := range tag.Attr {
			attributes[attribute.Key] = attribute.Val
		}
		rel := strings.Fields(strings.ToLower(attributes["rel"]))
		isIcon := false
		for _, value := range rel {
			isIcon = isIcon || value == "icon" || value == "apple-touch-icon" || value == "apple-touch-icon-precomposed"
		}
		if !isIcon || attributes["href"] == "" {
			continue
		}
		address, err := origin.Parse(attributes["href"])
		if err != nil {
			continue
		}
		size := 0
		for _, raw := range strings.Fields(attributes["sizes"]) {
			var width, height int
			if _, err := fmt.Sscanf(raw, "%dx%d", &width, &height); err == nil {
				size = max(size, min(width, height))
			}
		}
		candidates = append(candidates, candidate{address.String(), size})
	}
	sort.SliceStable(candidates, func(first, second int) bool { return candidates[first].size > candidates[second].size })
	result := []string{}
	seen := map[string]bool{}
	for _, candidate := range candidates {
		if !seen[candidate.address] && len(result) < 6 {
			result = append(result, candidate.address)
			seen[candidate.address] = true
		}
	}
	return result
}

func normalizeIcon(data []byte) ([]byte, error) {
	if len(data) > 2<<20 {
		return nil, fmt.Errorf("icon resource too large")
	}
	if bytes.Contains(bytes.TrimSpace(data), []byte("<svg")) {
		icon, err := oksvg.ReadIconStream(bytes.NewReader(data))
		if err != nil || icon.ViewBox.W <= 0 || icon.ViewBox.H <= 0 {
			return nil, fmt.Errorf("invalid SVG icon")
		}
		const size = 128
		raster := image.NewRGBA(image.Rect(0, 0, size, size))
		icon.SetTarget(0, 0, size, size)
		icon.Draw(rasterx.NewDasher(size, size, rasterx.NewScannerGV(size, size, raster, raster.Bounds())), 1)
		var output bytes.Buffer
		if err := png.Encode(&output, raster); err != nil {
			return nil, err
		}
		return output.Bytes(), nil
	}
	if len(data) >= 6 && binary.LittleEndian.Uint32(data[:4]) == 0x00010000 {
		count := int(binary.LittleEndian.Uint16(data[4:6]))
		for index := 0; index < count && 6+(index+1)*16 <= len(data); index++ {
			entry := data[6+index*16 : 6+(index+1)*16]
			offset := uint64(binary.LittleEndian.Uint32(entry[12:16]))
			length := uint64(binary.LittleEndian.Uint32(entry[8:12]))
			if offset >= uint64(6+count*16) && offset+length <= uint64(len(data)) && length >= 8 {
				payload := data[offset : offset+length]
				if !bytes.Equal(payload[:8], []byte("\x89PNG\r\n\x1a\n")) {
					if icon, err := normalizeICOBitmap(payload); err == nil {
						return icon, nil
					}
					continue
				}
				if icon, err := normalizeIcon(payload); err == nil {
					return icon, nil
				}
			}
		}
		return nil, fmt.Errorf("unsupported ICO image")
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width < 128 || config.Height < 128 || config.Width > 2048 || config.Height > 2048 {
		return nil, fmt.Errorf("icon must be between 128 and 2048 pixels")
	}
	decoded, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	var output bytes.Buffer
	if err := png.Encode(&output, decoded); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}
