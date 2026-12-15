package funnel

import (
	"strings"
	"testing"
)

func TestCustomWebsocketKeyRequestSizeChanges(t *testing.T) {
	f := newCustomWSFixture(t, nil)
	ws := f.dial(t)
	body := "{\"type\":\"response.create\",\"model\":\"gpt-6.1-sol\",\"input\":\"" + strings.Repeat("x", 1<<20) + "\"}"
	customWSSend(t, ws, body)
	customWSRead(t, ws, "response.completed", 0)
	f.edit(t, func(d *diskState) { k := d.Keys["client"]; limit := 1; k.MaxRequestBodyMiB = &limit; d.Keys[k.ID] = k })
	before := f.store.read().Usage[usageID("client")]
	customWSSend(t, ws, body)
	customWSRead(t, ws, "error", 413)
	if f.requests.Load() != 1 || f.store.read().Usage[usageID("client")] != before {
		t.Fatal("oversized frame reached upstream or consumed quota")
	}
	f.edit(t, func(d *diskState) { k := d.Keys["client"]; limit := 2; k.MaxRequestBodyMiB = &limit; d.Keys[k.ID] = k })
	customWSSend(t, ws, body)
	customWSRead(t, ws, "response.completed", 0)
	if f.upgrades.Load() != 1 || f.requests.Load() != 2 {
		t.Fatal("size setting required reconnect or changed upstream accounting")
	}

	f.edit(t, func(d *diskState) {
		k := d.Keys["client"]
		limit := 128
		k.MaxRequestBodyMiB = &limit
		d.Keys[k.ID] = k
	})
	larger := "{\"type\":\"response.create\",\"model\":\"gpt-6.1-sol\",\"input\":\"" + strings.Repeat("x", defaultProviderBodyBytes) + "\"}"
	customWSSend(t, ws, larger)
	customWSRead(t, ws, "response.completed", 0)
	if f.upgrades.Load() != 1 || f.requests.Load() != 3 {
		t.Fatal("raising a limit above the default required reconnect")
	}
}
