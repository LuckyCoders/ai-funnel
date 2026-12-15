package funnel

import (
	"encoding/json"
	"testing"
)

func TestBoundBudgetRequestCapsProtocolOutputFields(t *testing.T) {
	tests := []struct {
		name       string
		path       string
		body       string
		wantOutput int64
		wantField  string
	}{
		{"responses adds default cap", "/v1/responses", `{"model":"m","input":"hello"}`, defaultBudgetOutputTokens, "max_output_tokens"},
		{"responses retains lower cap", "/v1/responses", `{"model":"m","max_output_tokens":42}`, 42, "max_output_tokens"},
		{"responses lowers higher cap", "/v1/responses", `{"model":"m","max_output_tokens":9000}`, defaultBudgetOutputTokens, "max_output_tokens"},
		{"claude uses max tokens", "/v1/messages", `{"model":"m","max_tokens":200}`, 200, "max_tokens"},
		{"chat uses legacy field", "/v1/chat/completions", `{"model":"m","max_tokens":200}`, 200, "max_tokens"},
		{"chat uses completion field", "/v1/chat/completions", `{"model":"m","max_completion_tokens":100}`, 100, "max_completion_tokens"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			bounded, err := boundBudgetRequest([]byte(test.body), test.path)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(bounded.body, &fields); err != nil {
				t.Fatal(err)
			}
			var output int64
			if err := json.Unmarshal(fields[test.wantField], &output); err != nil {
				t.Fatal(err)
			}
			if output != test.wantOutput || bounded.outputTokenBound != test.wantOutput {
				t.Fatalf("cap = %d, bound = %d, want %d", output, bounded.outputTokenBound, test.wantOutput)
			}
			if bounded.inputTokenBound != int64(len(test.body)) {
				t.Fatalf("input bound = %d, want %d", bounded.inputTokenBound, len(test.body))
			}
		})
	}
}

func TestBoundBudgetRequestRejectsInvalidOutputLimits(t *testing.T) {
	for _, body := range []string{`{"max_output_tokens":0}`, `{"max_output_tokens":-1}`, `{"max_output_tokens":"12"}`} {
		if _, err := boundBudgetRequest([]byte(body), "/v1/responses"); err == nil {
			t.Errorf("accepted invalid request %s", body)
		}
	}
}

func TestBoundBudgetRequestRejectsUnboundedGeneration(t *testing.T) {
	for _, body := range []string{
		`{"n":2}`, `{"n":null}`,
		`{"previous_response_id":"resp-1"}`, `{"conversation":"conv-1"}`,
		`{"input":[{"type":"input_image","image_url":"https://example.com/image.png"}]}`,
		`{"messages":[{"role":"user","content":[{"type":"document","source":{"type":"url","url":"https://example.com/doc"}}]}]}`,
		`{"tools":[{"type":"web_search"}]}`,
		`{"max_output_tokens":10,"max_output_tokens":20}`,
		`{"Max_output_tokens":10}`,
	} {
		if _, err := boundBudgetRequest([]byte(body), "/v1/responses"); err == nil {
			t.Errorf("accepted unbounded request %s", body)
		}
	}
	for _, path := range []string{"/v1/responses/compact", "/backend-api/codex/responses/compact", "/unknown"} {
		if _, err := boundBudgetRequest([]byte(`{"input":"hello"}`), path); err == nil {
			t.Errorf("accepted unsupported endpoint %s", path)
		}
	}
}
