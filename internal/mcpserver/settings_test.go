package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"messwa/internal/accounts"
	"messwa/internal/config"
	"messwa/internal/store"
)

// Turning sell tasks on or off on the settings page changes the tools a
// connected agent sees, without a restart.
func TestSellToolsFollowSettings(t *testing.T) {
	ctx := context.Background()
	t.Setenv(accounts.LegacyKeyEnv, "")
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	accounts.CheapHashing()
	acc, _ := accounts.New(st, "")
	admin, _ := acc.Add(ctx, "boss", "long enough pw", accounts.Admin)
	tok, _, _ := acc.CreateToken(ctx, admin.ID, "")

	cfg := config.Default()
	cfg.ApplySaved(nil)
	s := New(cfg, st, nil)
	s.SetAccounts(acc)
	s.SetSellTasks(&fakeSell{st: st})
	h, err := s.HTTPHandler("", false)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	tr := &mcp.StreamableClientTransport{Endpoint: srv.URL, HTTPClient: &http.Client{Transport: headerRT{"Bearer " + tok}}, MaxRetries: -1, DisableStandaloneSSE: true}
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	hasSell := func() bool {
		t.Helper()
		res, err := sess.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(res.Tools, func(tool *mcp.Tool) bool { return tool.Name == "start_sell_task" })
	}

	if hasSell() {
		t.Fatal("sell tools listed before they were turned on")
	}
	if err := s.SaveSettings(ctx, config.Settings{"mcp.sell_tasks": json.RawMessage(`true`)}, admin.ID); err != nil {
		t.Fatal(err)
	}
	if !hasSell() {
		t.Fatal("sell tools missing after turning them on")
	}
	if err := s.SaveSettings(ctx, config.Settings{}, admin.ID); err != nil {
		t.Fatal(err)
	}
	if hasSell() {
		t.Fatal("sell tools still listed after turning them off")
	}

	// A save from another process reaches run on its next reload.
	if err := st.SaveSettings(ctx, map[string]json.RawMessage{"mcp.sell_tasks": json.RawMessage(`true`)}, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.ReloadSettings(ctx); err != nil {
		t.Fatal(err)
	}
	if !hasSell() || !cfg.Live().MCP.SellTasks {
		t.Fatal("reload didn't pick up the other process's save")
	}
}

func TestSaveSettingsOnly(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.ApplySaved(nil)
	s := New(cfg, st, nil)

	isSell := func(k string) bool { return k == "sell.show_price" || k == "sell.post_gap" }
	isShared := func(k string) bool { return !isSell(k) }

	if err := s.SaveSettings(ctx, config.Settings{
		"sell.show_price": json.RawMessage(`false`),
		"dedupe.window":   json.RawMessage(`7200`),
	}, 1); err != nil {
		t.Fatal(err)
	}

	// Replacing owned keys keeps unowned keys and drops omitted owned keys.
	if err := s.SaveSettingsOnly(ctx, config.Settings{"sell.post_gap": json.RawMessage(`10`)}, isSell, 1); err != nil {
		t.Fatal(err)
	}
	saved, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := saved["sell.show_price"]; ok {
		t.Fatalf("omitted owned key kept: %v", saved)
	}
	if string(saved["sell.post_gap"]) != "10" || string(saved["dedupe.window"]) != "7200" {
		t.Fatalf("after sell save = %v", saved)
	}
	if !cfg.Live().Sell.ShowPrice || cfg.Live().Sell.PostGap.Seconds() != 10 || cfg.Live().Dedupe.Window.Seconds() != 7200 {
		t.Fatalf("live config = %+v", cfg.Live())
	}

	// A key the caller doesn't own is refused.
	if err := s.SaveSettingsOnly(ctx, config.Settings{"sell.post_gap": json.RawMessage(`20`)}, isShared, 1); err == nil {
		t.Fatal("saved a key the caller doesn't own")
	}

	// Failed validation leaves both saved and live settings untouched.
	if err := s.SaveSettingsOnly(ctx, config.Settings{"dedupe.window": json.RawMessage(`1`)}, isShared, 1); err == nil {
		t.Fatal("bad dedupe.window succeeded")
	}
	saved, err = s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if string(saved["dedupe.window"]) != "7200" || string(saved["sell.post_gap"]) != "10" {
		t.Fatalf("failed save mutated store: %v", saved)
	}
	if cfg.Live().Dedupe.Window.Seconds() != 7200 {
		t.Fatalf("failed save mutated live config: %v", cfg.Live().Dedupe.Window)
	}

	// Clearing shared keys keeps owned per-user keys.
	if err := s.SaveSettingsOnly(ctx, config.Settings{}, isShared, 1); err != nil {
		t.Fatal(err)
	}
	saved, err = s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := saved["dedupe.window"]; ok || string(saved["sell.post_gap"]) != "10" {
		t.Fatalf("after shared clear = %v", saved)
	}
}

func TestSaveSettingsOnlyDropsStaleUnowned(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Seed the store with a valid unowned key and two stale unowned keys:
	// a group_count above the configured groups and an unknown key.
	if err := st.SaveSettings(ctx, map[string]json.RawMessage{
		"sell.show_price":  json.RawMessage(`false`),
		"sell.group_count": json.RawMessage(`3`),
		"old.key":          json.RawMessage(`1`),
	}, 1); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Groups = []string{"a@g.us"}
	initial, _, err := st.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ApplySaved(initial)
	s := New(cfg, st, nil)

	owns := func(k string) bool { return k == "dedupe.window" }

	// An invalid owned key must still be refused without mutating the store.
	if err := s.SaveSettingsOnly(ctx, config.Settings{"dedupe.window": json.RawMessage(`1`)}, owns, 1); err == nil {
		t.Fatal("bad owned key succeeded")
	}
	saved, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := saved["sell.group_count"]; !ok {
		t.Fatalf("failed save mutated store: %v", saved)
	}

	// A valid owned key saves, keeps valid unowned keys, and drops stale ones.
	if err := s.SaveSettingsOnly(ctx, config.Settings{"dedupe.window": json.RawMessage(`7200`)}, owns, 1); err != nil {
		t.Fatalf("SaveSettingsOnly with stale unowned keys failed: %v", err)
	}
	saved, err = s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if string(saved["dedupe.window"]) != "7200" || string(saved["sell.show_price"]) != "false" {
		t.Fatalf("saved = %v", saved)
	}
	if _, ok := saved["sell.group_count"]; ok {
		t.Fatalf("stale sell.group_count kept: %v", saved)
	}
	if _, ok := saved["old.key"]; ok {
		t.Fatalf("stale unknown key kept: %v", saved)
	}
	if cfg.Live().Dedupe.Window.Seconds() != 7200 || cfg.Live().Sell.ShowPrice || cfg.Live().Sell.GroupCount != 0 {
		t.Fatalf("live config = %+v", cfg.Live())
	}
}

func TestSaveSettingsOnlyKeepsCoupledUnowned(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Seed the store with coupled sell settings that override config.toml's group_count.
	if err := st.SaveSettings(ctx, map[string]json.RawMessage{
		"sell.groups":      json.RawMessage(`["a@g.us"]`),
		"sell.group_count": json.RawMessage(`0`),
	}, 1); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Groups = []string{"a@g.us", "b@g.us"}
	cfg.Sell.GroupCount = 2
	initial, _, err := st.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if skipped := cfg.ApplySaved(initial); len(skipped) != 0 {
		t.Fatalf("ApplySaved skipped = %v", skipped)
	}
	s := New(cfg, st, nil)

	owns := func(k string) bool { return k == "dedupe.window" }

	if err := s.SaveSettingsOnly(ctx, config.Settings{"dedupe.window": json.RawMessage(`7200`)}, owns, 1); err != nil {
		t.Fatalf("SaveSettingsOnly with coupled unowned keys failed: %v", err)
	}
	saved, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if string(saved["dedupe.window"]) != "7200" || string(saved["sell.groups"]) != `["a@g.us"]` || string(saved["sell.group_count"]) != "0" {
		t.Fatalf("saved = %v", saved)
	}
	if cfg.Live().Dedupe.Window.Seconds() != 7200 || !slices.Equal(cfg.Live().Sell.Groups, []string{"a@g.us"}) || cfg.Live().Sell.GroupCount != 0 {
		t.Fatalf("live config = %+v", cfg.Live())
	}
}

func TestSaveSettingsOnlyKeepsCoupledUnownedWithStaleKnownKey(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Seed the store with coupled sell settings that override config.toml's
	// group_count, plus a stale known unowned key that forces ApplySaved's fallback.
	if err := st.SaveSettings(ctx, map[string]json.RawMessage{
		"sell.groups":      json.RawMessage(`["a@g.us"]`),
		"sell.group_count": json.RawMessage(`0`),
		"sell.post_gap":    json.RawMessage(`1`),
	}, 1); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Groups = []string{"a@g.us", "b@g.us"}
	cfg.Sell.GroupCount = 2
	initial, _, err := st.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if skipped := cfg.ApplySaved(initial); len(skipped) != 1 || skipped["sell.post_gap"] == nil {
		t.Fatalf("ApplySaved skipped = %v, want only sell.post_gap", skipped)
	}
	s := New(cfg, st, nil)

	owns := func(k string) bool { return k == "dedupe.window" }

	if err := s.SaveSettingsOnly(ctx, config.Settings{"dedupe.window": json.RawMessage(`7200`)}, owns, 1); err != nil {
		t.Fatalf("SaveSettingsOnly with coupled unowned and stale known keys failed: %v", err)
	}
	saved, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if string(saved["dedupe.window"]) != "7200" || string(saved["sell.groups"]) != `["a@g.us"]` || string(saved["sell.group_count"]) != "0" {
		t.Fatalf("saved = %v", saved)
	}
	if _, ok := saved["sell.post_gap"]; ok {
		t.Fatalf("stale sell.post_gap kept: %v", saved)
	}
	if cfg.Live().Dedupe.Window.Seconds() != 7200 || !slices.Equal(cfg.Live().Sell.Groups, []string{"a@g.us"}) || cfg.Live().Sell.GroupCount != 0 {
		t.Fatalf("live config = %+v", cfg.Live())
	}
}
