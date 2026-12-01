package dashboard

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"messwa/internal/accounts"
	"messwa/internal/config"
	"messwa/internal/mcpserver"
	"messwa/internal/meals"
	"messwa/internal/wording"
)

func TestSettingsAPI(t *testing.T) {
	st := newTestStore(t)
	cfg := config.Default()
	cfg.Groups = []string{"a@g.us", "b@g.us"}
	cfg.ApplySaved(nil)
	if err := st.SetGroupName(t.Context(), "a@g.us", "Mess Buy Sell"); err != nil {
		t.Fatal(err)
	}
	d := startDashboard(t, cfg, st, mcpserver.New(cfg, st, nil), NewHub())

	// Members get only per-user settings on /api/settings and 403 on /api/admin/settings.
	member := d.as(t, accounts.Member)
	var mine settingsState
	if res := member.get(t, "/api/settings", &mine); res.StatusCode != 200 {
		t.Fatalf("member GET = %d", res.StatusCode)
	}
	for k := range mine.Values {
		if !perUserSetting(k) {
			t.Errorf("member sees %s on /api/settings", k)
		}
	}
	for k := range mine.Defaults {
		if !perUserSetting(k) {
			t.Errorf("member sees default %s on /api/settings", k)
		}
	}
	if _, ok := mine.Values["sell.show_price"]; !ok {
		t.Error("member doesn't see their selling settings")
	}
	if res := member.send(t, "PUT", "/api/settings", map[string]any{"values": map[string]any{"dedupe.window": "2h"}}); res.StatusCode != 403 {
		t.Fatalf("member PUT of a shared setting = %d, want 403", res.StatusCode)
	}
	if res := member.get(t, "/api/admin/settings", nil); res.StatusCode != 403 {
		t.Fatalf("member GET /api/admin/settings = %d, want 403", res.StatusCode)
	}
	if res := member.send(t, "PUT", "/api/admin/settings", map[string]any{"values": map[string]any{"dedupe.window": 7200}}); res.StatusCode != 403 {
		t.Fatalf("member PUT /api/admin/settings = %d, want 403", res.StatusCode)
	}
	if res := member.get(t, "/settings.html", nil); res.StatusCode != 200 {
		t.Fatalf("member settings page = %d, want 200", res.StatusCode)
	}
	if res := member.get(t, "/admin-settings.html", nil); res.StatusCode == 200 {
		t.Fatal("member opened the app settings page")
	}

	// Admins also get only per-user settings on /api/settings.
	admin := d.as(t, accounts.Admin)
	if res := admin.get(t, "/admin-settings.html", nil); res.StatusCode != 200 {
		t.Fatalf("admin app settings page = %d, want 200", res.StatusCode)
	}
	var got settingsState
	if res := admin.get(t, "/api/settings", &got); res.StatusCode != 200 {
		t.Fatalf("admin GET /api/settings = %d", res.StatusCode)
	}
	for k := range got.Values {
		if !perUserSetting(k) {
			t.Errorf("admin sees shared key %s on /api/settings", k)
		}
	}
	if got.Values["sell.show_price"] != true || len(got.Saved) != 0 || len(got.Groups) != 2 || got.Groups[0].Name != "Mess Buy Sell" || len(got.Meals) != 4 {
		t.Fatalf("state = %+v", got)
	}

	// Admin GET /api/admin/settings has only shared keys and meals.times.
	var adminGot settingsState
	if res := admin.get(t, "/api/admin/settings", &adminGot); res.StatusCode != 200 {
		t.Fatalf("admin GET /api/admin/settings = %d", res.StatusCode)
	}
	for k := range adminGot.Values {
		if perUserSetting(k) {
			t.Errorf("admin sees per-user key %s on /api/admin/settings", k)
		}
	}
	if _, ok := adminGot.Values["dedupe.window"]; !ok {
		t.Error("admin /api/admin/settings missing dedupe.window")
	}
	if _, ok := adminGot.Values[mealTimesKey]; !ok {
		t.Error("admin /api/admin/settings missing meals.times")
	}

	put := func(path string, values map[string]any) (int, settingsState, string) {
		res := admin.send(t, "PUT", path, map[string]any{"values": values})
		defer res.Body.Close()
		var out settingsState
		var e struct{ Error string }
		if res.StatusCode == 200 {
			json.NewDecoder(res.Body).Decode(&out)
		} else {
			json.NewDecoder(res.Body).Decode(&e)
		}
		return res.StatusCode, out, e.Error
	}
	code, _, msg := put("/api/settings", map[string]any{"sell.post_gap": 1})
	if code != 400 || msg == "" {
		t.Fatalf("bad post_gap: %d %q", code, msg)
	}
	if cfg.Live().Sell.PostGap.Seconds() != 3 {
		t.Fatal("a refused save changed the live config")
	}

	// Shared key on /api/settings is rejected with 403 even for an admin.
	if code, _, msg = put("/api/settings", map[string]any{"dedupe.window": 7200}); code != 403 || !strings.Contains(msg, "only admins change dedupe.window") {
		t.Fatalf("shared key on /api/settings: %d %q", code, msg)
	}
	// Per-user key on /api/admin/settings is rejected with 400.
	if code, _, msg = put("/api/admin/settings", map[string]any{"sell.show_price": false}); code != 400 || msg == "" {
		t.Fatalf("per-user key on /api/admin/settings: %d %q", code, msg)
	}

	// Save per-user settings, then save shared settings: per-user keys stay saved.
	code, got, msg = put("/api/settings", map[string]any{"sell.show_price": false, "sales.monthly_fee": 3000})
	if code != 200 {
		t.Fatalf("user save: %d %s", code, msg)
	}
	if cfg.Live().Sell.ShowPrice || cfg.Live().Sales.MonthlyFee != 3000 {
		t.Fatal("user save didn't reach the live config")
	}
	if len(got.Saved) != 2 || got.Values["sell.show_price"] != false || got.Defaults["sell.show_price"] != true {
		t.Fatalf("after user save = %+v", got)
	}

	code, adminGot, msg = put("/api/admin/settings", map[string]any{"messes.veg_only": map[string]bool{"bakul": true}, "dedupe.window": 7200})
	if code != 200 {
		t.Fatalf("admin save: %d %s", code, msg)
	}
	if len(adminGot.Saved) != 2 || cfg.Live().Dedupe.Window.Seconds() != 7200 {
		t.Fatalf("after admin save = %+v", adminGot)
	}
	// veg_only waits for a restart; the running config keeps the old value.
	if len(adminGot.Restart) != 1 || adminGot.Restart[0] != "messes.veg_only" || cfg.VegOnly("bakul") {
		t.Fatalf("restart = %v, running bakul veg_only = %v", adminGot.Restart, cfg.VegOnly("bakul"))
	}
	// Admin save kept the saved per-user keys.
	if cfg.Live().Sell.ShowPrice || cfg.Live().Sales.MonthlyFee != 3000 {
		t.Fatal("admin save wiped per-user keys")
	}
	admin.get(t, "/api/settings", &got)
	if !slices.Contains(got.Saved, "sell.show_price") || !slices.Contains(got.Saved, "sales.monthly_fee") || slices.Contains(got.Saved, "dedupe.window") {
		t.Fatalf("user saved after admin save = %v", got.Saved)
	}

	// User save replaces per-user keys and keeps saved shared keys.
	code, got, msg = put("/api/settings", map[string]any{"sell.show_price": false})
	if code != 200 {
		t.Fatalf("second user save: %d %s", code, msg)
	}
	if slices.Contains(got.Saved, "sales.monthly_fee") || !slices.Contains(got.Saved, "sell.show_price") {
		t.Fatalf("user saved = %v", got.Saved)
	}
	if cfg.Live().Dedupe.Window.Seconds() != 7200 {
		t.Fatalf("user save wiped dedupe.window: %v", cfg.Live().Dedupe.Window)
	}
	admin.get(t, "/api/admin/settings", &adminGot)
	if !slices.Contains(adminGot.Saved, "dedupe.window") || !slices.Contains(adminGot.Saved, "messes.veg_only") {
		t.Fatalf("admin saved after user save = %v", adminGot.Saved)
	}

	// Empty user save resets per-user keys and still keeps shared keys.
	if code, got, _ = put("/api/settings", map[string]any{}); code != 200 || len(got.Saved) != 0 || !cfg.Live().Sell.ShowPrice {
		t.Fatalf("user reset: %d %+v", code, got)
	}
	if cfg.Live().Dedupe.Window.Seconds() != 7200 {
		t.Fatalf("user reset wiped dedupe.window: %v", cfg.Live().Dedupe.Window)
	}

	// Empty admin save resets shared keys.
	if code, adminGot, _ = put("/api/admin/settings", map[string]any{}); code != 200 || len(adminGot.Saved) != 0 || cfg.Live().Dedupe.Window.Seconds() == 7200 {
		t.Fatalf("admin reset: %d %+v", code, adminGot)
	}
}

func TestSettingsReadsScreenshots(t *testing.T) {
	for _, reads := range []bool{false, true} {
		st := newTestStore(t)
		cfg := config.Default()
		cfg.Sell.AcceptPaymentImages = reads
		cfg.ApplySaved(nil)
		accounts.CheapHashing()
		acc, err := accounts.New(st, testSecret)
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(Handler(cfg, mcpserver.New(cfg, st, nil), NewHub(), acc, reads))
		defer srv.Close()
		d := &testDash{srv, acc}
		member := d.as(t, accounts.Member)

		var raw map[string]any
		if res := member.get(t, "/api/settings", &raw); res.StatusCode != 200 {
			t.Fatalf("reads=%v GET = %d", reads, res.StatusCode)
		}
		v, ok := raw["reads_screenshots"]
		if !ok || v != reads {
			t.Fatalf("reads=%v: reads_screenshots = %v (present=%v)", reads, v, ok)
		}
		img, ok := raw["accepts_payment_images"]
		if !ok || img != reads {
			t.Fatalf("reads=%v: accepts_payment_images = %v (present=%v)", reads, img, ok)
		}
	}
}

// An admin's meal times apply to every account at once; a member can't
// change them, and a member's own save leaves them alone.
func TestSettingsMealTimes(t *testing.T) {
	defer meals.SetShared(nil)
	st := newTestStore(t)
	cfg := config.Default()
	cfg.ApplySaved(nil)
	d := startDashboard(t, cfg, st, mcpserver.New(cfg, st, nil), NewHub())
	admin := d.as(t, accounts.Admin)
	member := d.as(t, accounts.Member)
	put := func(c *testClient, path string, values map[string]any) int {
		res := c.send(t, "PUT", path, map[string]any{"values": values})
		res.Body.Close()
		return res.StatusCode
	}
	bf := map[string]config.MealTime{"breakfast": {Starts: "06:30", Ends: "10:30"}}

	if code := put(admin, "/api/admin/settings", map[string]any{"meals.times": bf}); code != 200 {
		t.Fatalf("admin save = %d", code)
	}
	if ts := meals.Times(cfg); ts[0].Starts != "06:30" || ts[0].Ends != "10:30" {
		t.Fatalf("breakfast = %+v", ts[0])
	}
	var got settingsState
	admin.get(t, "/api/admin/settings", &got)
	if !slices.Contains(got.Saved, "meals.times") || slices.Contains(got.Restart, "meals.times") {
		t.Fatalf("saved = %v, restart = %v", got.Saved, got.Restart)
	}

	overlap := map[string]config.MealTime{"breakfast": {Starts: "06:30", Ends: "13:00"}}
	if code := put(admin, "/api/admin/settings", map[string]any{"meals.times": overlap}); code != 400 {
		t.Fatalf("overlapping save = %d, want 400", code)
	}
	if code := put(member, "/api/settings", map[string]any{"meals.times": overlap}); code != 403 {
		t.Fatalf("member save on /api/settings = %d, want 403", code)
	}
	if code := put(admin, "/api/settings", map[string]any{"meals.times": bf}); code != 403 {
		t.Fatalf("admin save of meals.times on /api/settings = %d, want 403", code)
	}
	if code := put(member, "/api/admin/settings", map[string]any{"meals.times": bf}); code != 403 {
		t.Fatalf("member save on /api/admin/settings = %d, want 403", code)
	}
	if code := put(member, "/api/settings", map[string]any{"sell.show_price": false}); code != 200 {
		t.Fatalf("member's own save = %d", code)
	}
	if meals.Shared()["breakfast"] != bf["breakfast"] {
		t.Fatalf("shared = %v", meals.Shared())
	}

	// Left out of an admin's save, they go back to config.toml.
	if code := put(admin, "/api/admin/settings", map[string]any{}); code != 200 || meals.Shared() != nil {
		t.Fatalf("reset = %d, shared = %v", code, meals.Shared())
	}
}

// A member rewrites the bot's messages: the page gets every slot and
// variable, a bad message is refused with why, and a good one goes live.
func TestSettingsMessages(t *testing.T) {
	st := newTestStore(t)
	cfg := config.Default()
	cfg.ApplySaved(nil)
	d := startDashboard(t, cfg, st, mcpserver.New(cfg, st, nil), NewHub())
	member := d.as(t, accounts.Member)

	var got settingsState
	if res := member.get(t, "/api/settings", &got); res.StatusCode != 200 {
		t.Fatalf("GET = %d", res.StatusCode)
	}
	if len(got.Wording.Slots) != len(wording.Slots) || len(got.Wording.Vars) != len(wording.Vars) || got.Values["sell.own_wording"] != true {
		t.Fatalf("wording = %+v, own_wording = %v", got.Wording, got.Values["sell.own_wording"])
	}
	for _, s := range got.Wording.Slots {
		if !slices.Contains(s.Uses, "meal") {
			t.Errorf("%s: uses %v, want every variable it can use", s.ID, s.Uses)
		}
	}

	put := func(msgs string) (int, string) {
		res := member.send(t, "PUT", "/api/settings", map[string]any{"values": map[string]any{"sell.messages": json.RawMessage(msgs)}})
		defer res.Body.Close()
		var e struct{ Error string }
		json.NewDecoder(res.Body).Decode(&e)
		return res.StatusCode, e.Error
	}
	if code, msg := put(`{"counter": [["take it for cheap"]]}`); code != 400 || !strings.Contains(msg, "needs {price}") {
		t.Fatalf("counter without a price: %d %q", code, msg)
	}
	if code, msg := put(`{"counter": [["ok [{buyer} ]{price}", "last one"]], "nudge": [["yes or no?"], ["are you buying?"], ["interested?"]]}`); code != 200 {
		t.Fatalf("save: %d %q", code, msg)
	}
	live := cfg.Live().Sell.Messages
	if len(live) != 1 || live["counter"][0][1] != "last one" {
		t.Fatalf("live messages = %v, want only the counter (the nudge matches the default)", live)
	}
}

func TestSettingsAlertsAPI(t *testing.T) {
	st := newTestStore(t)
	cfg := config.Default()
	cfg.ApplySaved(nil)
	d := startDashboard(t, cfg, st, mcpserver.New(cfg, st, nil), NewHub())
	member := d.as(t, accounts.Member)

	var got settingsState
	if res := member.get(t, "/api/settings", &got); res.StatusCode != 200 {
		t.Fatalf("GET = %d", res.StatusCode)
	}
	if got.Values["alerts.whatsapp"] != false || got.Defaults["alerts.whatsapp"] != false {
		t.Fatalf("alerts.whatsapp = %v / %v, want false", got.Values["alerts.whatsapp"], got.Defaults["alerts.whatsapp"])
	}
	if got.Values["alerts.quiet_start"] != "00:00" || got.Values["alerts.quiet_end"] != "07:00" {
		t.Fatalf("quiet hours = %v..%v", got.Values["alerts.quiet_start"], got.Values["alerts.quiet_end"])
	}

	res := member.send(t, "PUT", "/api/settings", map[string]any{"values": map[string]any{
		"alerts.whatsapp":     true,
		"alerts.kinds":        []string{"refund", "blocked"},
		"alerts.quiet_start":  "23:00",
		"alerts.quiet_end":    "07:30",
		"alerts.max_per_hour": 10,
	}})
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("member save alerts = %d, want 200", res.StatusCode)
	}
	live := cfg.Live().Alerts
	if !live.WhatsApp || !slices.Equal(live.Kinds, []string{"refund", "blocked"}) || live.QuietStart != "23:00" || live.QuietEnd != "07:30" || live.MaxPerHour != 10 {
		t.Fatalf("live alerts = %+v", live)
	}

	bad := member.send(t, "PUT", "/api/settings", map[string]any{"values": map[string]any{
		"alerts.kinds": []string{"bogus"},
	}})
	bad.Body.Close()
	if bad.StatusCode != 400 {
		t.Fatalf("bad alert kind = %d, want 400", bad.StatusCode)
	}
}
