package config

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExampleConfig(t *testing.T) {
	c, err := Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Meals) != 4 || len(c.Messes) != 4 {
		t.Errorf("defaults: %d meals, %d messes", len(c.Meals), len(c.Messes))
	}
	if c.Dedupe.Window.Hours() != 24 || c.DMs.Retention.Hours() != 24 {
		t.Errorf("durations: %v %v", c.Dedupe.Window, c.DMs.Retention)
	}
}

func TestTablesReplaceDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.toml")
	os.WriteFile(p, []byte("[[messes]]\nname = \"north\"\n"), 0o600)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Messes) != 1 || len(c.Meals) != 4 {
		t.Errorf("got %d messes, %d meals", len(c.Messes), len(c.Meals))
	}
}

func TestSellSettings(t *testing.T) {
	c := Default()
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	if len(c.Sell.Groups) != 0 || c.Sell.GroupCount != 0 || !c.Sell.ShowPrice || c.Sell.MentionExtras || c.Sell.PostGap.Seconds() != 3 {
		t.Errorf("defaults changed today's offer: %+v", c.Sell)
	}
	load := func(body string) (*Config, error) {
		p := filepath.Join(t.TempDir(), "c.toml")
		os.WriteFile(p, []byte(body), 0o600)
		return Load(p)
	}
	c, err := load("groups = [\"1@g.us\", \"2@g.us\"]\n[sell]\ngroup_count = 2\nshow_price = false\nmention_extras = true\npost_gap = \"30s\"\n")
	if err != nil || c.Sell.GroupCount != 2 || c.Sell.ShowPrice || !c.Sell.MentionExtras || c.Sell.PostGap.Seconds() != 30 {
		t.Fatalf("sell = %+v, %v", c.Sell, err)
	}
	if !c.Sell.Repost || c.Sell.RepostMessages != 10 || c.Sell.RepostListings != 3 || c.Sell.MaxReposts != 20 {
		t.Errorf("repost settings = %+v", c.Sell)
	}
	// repost_after is gone; an old config.toml that still sets it loads.
	c, err = load("[sell]\nrepost = false\nrepost_after = \"10m\"\nrepost_messages = 15\nmax_reposts = 0\n")
	if err != nil || c.Sell.Repost || c.Sell.RepostMessages != 15 || c.Sell.RepostListings != 3 || c.Sell.MaxReposts != 0 {
		t.Fatalf("repost settings = %+v, %v", c.Sell, err)
	}
	for name, body := range map[string]string{
		"both":          "groups = [\"1@g.us\"]\n[sell]\ngroups = [\"Mess\"]\ngroup_count = 1\n",
		"count high":    "groups = [\"1@g.us\"]\n[sell]\ngroup_count = 2\n",
		"count low":     "[sell]\ngroup_count = -1\n",
		"empty group":   "[sell]\ngroups = [\" \"]\n",
		"gap too short": "[sell]\npost_gap = \"1s\"\n",
		"bad count":     "[sell]\nrepost_listings = -1\n",
		"many reposts":  "[sell]\nmax_reposts = 21\n",
		"silence short": "[sell]\nnegotiation_silence = \"30s\"\n",
		"silence long":  "[sell]\nnegotiation_silence = \"31m\"\n",
	} {
		if _, err := load(body); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestHiddenMeal(t *testing.T) {
	c := Default()
	if c.HiddenMeal("snacks") {
		t.Error("snacks hidden with hide_snacks off")
	}
	c.HideSnacks = true
	for meal, want := range map[string]bool{"snacks": true, "snacks#f1": true, "dinner": false, "": false} {
		if got := c.HiddenMeal(meal); got != want {
			t.Errorf("HiddenMeal(%q) = %v, want %v", meal, got, want)
		}
	}
}

func TestPushConfig(t *testing.T) {
	c := Default()
	if c.Push.Subject != DefaultPushSubject || c.Push.VAPIDPublic != "" || c.Push.VAPIDPrivate != "" {
		t.Fatalf("unexpected default push config: %+v", c.Push)
	}
	load := func(body string) (*Config, error) {
		p := filepath.Join(t.TempDir(), "c.toml")
		os.WriteFile(p, []byte(body), 0o600)
		return Load(p)
	}

	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubRaw := base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes())
	privRaw := base64.RawURLEncoding.EncodeToString(priv.Bytes())
	pubPadded := base64.URLEncoding.EncodeToString(priv.PublicKey().Bytes())
	otherPub := base64.RawURLEncoding.EncodeToString(otherPriv.PublicKey().Bytes())

	got, err := load("[push]\nvapid_public = \"" + pubPadded + "\"\nvapid_private = \"" + privRaw + "\"\nsubject = \"https://messwa.example.com\"\n")
	if err != nil {
		t.Fatalf("valid push config failed: %v", err)
	}
	if got.Push.VAPIDPublic != pubRaw || strings.Contains(got.Push.VAPIDPublic, "=") {
		t.Errorf("public key not normalized to unpadded base64url: %q", got.Push.VAPIDPublic)
	}

	for name, body := range map[string]string{
		"only public":   "[push]\nvapid_public = \"" + pubRaw + "\"\n",
		"only private":  "[push]\nvapid_private = \"" + privRaw + "\"\n",
		"mismatch pair": "[push]\nvapid_public = \"" + otherPub + "\"\nvapid_private = \"" + privRaw + "\"\n",
		"bad scheme":    "[push]\nsubject = \"alerts@example.com\"\n",
		"bad mailto":    "[push]\nsubject = \"mailto:notanemail\"\n",
		"bad https":     "[push]\nsubject = \"https://\"\n",
	} {
		if _, err := load(body); err == nil {
			t.Errorf("%s: accepted invalid push config", name)
		}
	}
}
