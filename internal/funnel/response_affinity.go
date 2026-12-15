package funnel

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

type ResponseAffinity struct {
	Ambiguous    bool      `json:"ambiguous,omitempty"`
	ConnectionID string    `json:"connectionId"`
	AccountID    string    `json:"accountId"`
	Fingerprint  string    `json:"fingerprint"`
	At           time.Time `json:"at"`
}

func affinityKey(keyID, kind, id string) string { return digest(keyID + "|" + kind + "|" + id) }
func affinityFingerprint(conn Connection, account string) string {
	identity := conn.Provider + "|" + conn.ID + "|" + account + "|" + conn.BaseURL + "|" + conn.WireAPI
	for _, value := range conn.CustomAccounts {
		if value.ID == account {
			identity += "|" + digest(value.APIKey)
			break
		}
	}
	return digest(identity)
}

func findResponseAffinity(d diskState, keyID string, previous, conversation json.RawMessage) (*ResponseAffinity, error) {
	var found *ResponseAffinity
	for _, field := range []struct {
		kind  string
		value json.RawMessage
	}{{"response", previous}, {"conversation", conversation}} {
		if len(field.value) == 0 || string(field.value) == "null" || string(field.value) == `""` {
			continue
		}
		var id string
		if json.Unmarshal(field.value, &id) != nil {
			var object struct {
				ID string `json:"id"`
			}
			if field.kind != "conversation" || json.Unmarshal(field.value, &object) != nil {
				return nil, fmt.Errorf("Supply a valid state reference.")
			}
			id = object.ID
		}
		if id == "" || len(id) > 512 {
			return nil, fmt.Errorf("Supply a valid state reference.")
		}
		entry, exists := d.ResponseAffinities[affinityKey(keyID, field.kind, id)]
		if !exists || now().Sub(entry.At) > 30*24*time.Hour {
			return nil, fmt.Errorf("This state reference has no retained upstream affinity for this key. Start a new response or use its original connection URL.")
		}
		if entry.Ambiguous {
			return nil, fmt.Errorf("This state reference was returned by different upstream routes. Use its original connection URL.")
		}
		if found != nil && (found.ConnectionID != entry.ConnectionID || found.AccountID != entry.AccountID || found.Fingerprint != entry.Fingerprint) {
			return nil, fmt.Errorf("State references belong to different upstream routes.")
		}
		conn, exists := d.Connections[entry.ConnectionID]
		if !exists || !conn.Enabled || entry.Fingerprint != affinityFingerprint(conn, entry.AccountID) {
			return nil, fmt.Errorf("The upstream for this state reference changed or is unavailable.")
		}
		copy := entry
		found = &copy
	}
	return found, nil
}

// Captures only bounded response identifiers. Prompts and generated content
// never enter persistent affinity state. Unknown/evicted IDs fail closed.
type affinityWriter struct {
	gin.ResponseWriter
	app          *App
	connection   Connection
	keyID        string
	selected     *atomic.Pointer[core.Auth]
	buffer       []byte
	event        []byte
	discardEvent bool
	discard      bool
	saved        map[string]bool
}

const maxAffinityFrame = 1 << 20

func (w *affinityWriter) Write(body []byte) (int, error) {
	w.capture(body)
	return w.ResponseWriter.Write(body)
}
func (w *affinityWriter) WriteString(body string) (int, error) { return w.Write([]byte(body)) }
func (w *affinityWriter) capture(body []byte) {
	if w.Status() >= 400 {
		return
	}
	if !strings.Contains(w.Header().Get("Content-Type"), "text/event-stream") {
		if len(w.buffer) < maxAffinityFrame {
			w.buffer = append(w.buffer, body[:min(len(body), maxAffinityFrame-len(w.buffer))]...)
		}
		return
	}
	for len(body) > 0 {
		line, rest, newline := bytes.Cut(body, []byte{'\n'})
		if !w.discard {
			if len(w.buffer)+len(line) > maxAffinityFrame {
				w.buffer = nil
				w.discard = true
			} else {
				w.buffer = append(w.buffer, line...)
			}
		}
		if !newline {
			return
		}
		if !w.discard {
			line := bytes.TrimSuffix(w.buffer, []byte{'\r'})
			if len(line) == 0 {
				if !w.discardEvent {
					w.readIDs(w.event)
				}
				w.event, w.discardEvent = nil, false
			} else if data, ok := bytes.CutPrefix(line, []byte("data:")); ok && !w.discardEvent {
				if len(w.event)+len(data)+1 > maxAffinityFrame {
					w.event, w.discardEvent = nil, true
				} else {
					w.event = append(append(w.event, data...), '\n')
				}
			}
		} else {
			w.discardEvent = true
		}
		w.buffer, w.discard = nil, false
		body = rest
	}
}

func (w *affinityWriter) finish() {
	if w.Status() < 400 && !strings.Contains(w.Header().Get("Content-Type"), "text/event-stream") {
		w.readIDs(w.buffer)
	}
}

func (w *affinityWriter) readIDs(body []byte) {
	// Decode the top-level header fields incrementally. Large output that
	// follows them need not fit in the capture buffer.
	decoder := json.NewDecoder(bytes.NewReader(body))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return
	}
	var id, conversation string
	for decoder.More() {
		name, err := decoder.Token()
		if err != nil {
			break
		}
		var raw json.RawMessage
		if err = decoder.Decode(&raw); err != nil {
			break
		}
		switch name {
		case "id":
			_ = json.Unmarshal(raw, &id)
		case "conversation":
			if json.Unmarshal(raw, &conversation) != nil {
				var value struct{ ID string }
				if json.Unmarshal(raw, &value) == nil {
					conversation = value.ID
				}
			}
		case "response":
			w.readIDs(raw)
		}
	}
	account := ""
	if w.connection.isCustom() && len(w.connection.CustomAccounts) == 1 {
		account = w.connection.CustomAccounts[0].ID
	}
	if w.selected != nil {
		if selected := w.selected.Load(); selected != nil {
			account = selected.ID
		}
	}
	if account == "" {
		return
	}
	for _, value := range []struct{ kind, id string }{{"response", id}, {"conversation", conversation}} {
		if value.id == "" || len(value.id) > 512 {
			continue
		}
		key := affinityKey(w.keyID, value.kind, value.id)
		if w.saved == nil {
			w.saved = map[string]bool{}
		}
		if w.saved[key] || len(w.saved) >= 8 {
			continue
		}
		w.saved[key] = true
		_ = w.app.store.change(func(d *diskState) error {
			if d.ResponseAffinities == nil {
				d.ResponseAffinities = map[string]ResponseAffinity{}
			}
			for saved, entry := range d.ResponseAffinities {
				if now().Sub(entry.At) > 30*24*time.Hour {
					delete(d.ResponseAffinities, saved)
				}
			}
			entry := ResponseAffinity{ConnectionID: w.connection.ID, AccountID: account, Fingerprint: affinityFingerprint(w.connection, account), At: now()}
			if previous, exists := d.ResponseAffinities[key]; exists {
				entry.Ambiguous = previous.Ambiguous || previous.ConnectionID != entry.ConnectionID || previous.AccountID != entry.AccountID || previous.Fingerprint != entry.Fingerprint
			}
			d.ResponseAffinities[key] = entry
			return nil
		})
	}
}

var _ io.StringWriter = (*affinityWriter)(nil)
