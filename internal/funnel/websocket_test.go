package funnel

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebsocketModelAccessReadsBeyondPreviousBodyLimit(t *testing.T) {
	store, err := NewStore(t.TempDir(), "websocket-body-test-admin")
	if err != nil {
		t.Fatal(err)
	}
	access := &websocketAccess{app: &App{store: store}}
	ctx := context.WithValue(context.Background(), websocketPolicyKey{}, websocketPolicy{})
	body := io.MultiReader(
		strings.NewReader(`{"input":"`),
		io.LimitReader(repeatedBodyByte('x'), (16<<20)+1),
		strings.NewReader(`","model":"fixture-model"}`),
	)
	request := httptest.NewRequest("POST", "/", body)
	_, authError := access.Authenticate(ctx, request)
	if authError == nil || authError.StatusCode != 401 {
		t.Fatalf("large turn did not reach credential validation: %v", authError)
	}
}

type repeatedBodyByte byte

func (b repeatedBodyByte) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(b)
	}
	return len(p), nil
}
