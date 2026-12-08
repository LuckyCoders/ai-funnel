package funnel

import (
	"testing"
)

func TestNewStoreMigratesLegacyCustomConnection(t *testing.T) {
	dir := t.TempDir()
	admin := "legacy-migration-dashboard-key"
	store, err := NewStore(dir, admin)
	if err != nil {
		t.Fatal(err)
	}

	created := now()
	if err := store.change(func(d *diskState) error {
		d.Connections["legacy"] = Connection{
			ID:        "legacy",
			Kind:      "custom",
			Name:      "Legacy custom",
			APIKey:    " sk-legacy-upstream ",
			CreatedAt: created,
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	migrated, err := NewStore(dir, admin)
	if err != nil {
		t.Fatal(err)
	}
	conn, ok := migrated.state.Connections["legacy"]
	if !ok {
		t.Fatal("legacy connection was lost")
	}
	if conn.Provider != "custom" || conn.Kind != "" || conn.APIKey != "" {
		t.Fatalf("legacy connection was not canonicalized: %#v", conn)
	}
	if !conn.SupportsStreaming || !conn.SupportsNonStreaming {
		t.Fatalf("legacy capability defaults were not restored: %#v", conn)
	}
	if len(conn.CustomAccounts) != 1 {
		t.Fatalf("got %d migrated accounts, want 1", len(conn.CustomAccounts))
	}
	account := conn.CustomAccounts[0]
	if account.APIKey != "sk-legacy-upstream" || account.ID != "custom-account-"+digest(account.APIKey)[:16] {
		t.Fatalf("legacy key was not moved to the canonical account: %#v", account)
	}

	reopened, err := NewStore(dir, admin)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.state.Connections["legacy"].CustomAccounts[0].APIKey; got != "sk-legacy-upstream" {
		t.Fatalf("migrated key did not persist: %q", got)
	}
}
