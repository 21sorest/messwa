package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	wp "github.com/SherClockHolmes/webpush-go"

	"messwa/internal/accounts"
	"messwa/internal/config"
	"messwa/internal/dashboard"
	"messwa/internal/notify"
	"messwa/internal/store"
)

func TestRegisterWebPushChannelAndBadgeCount(t *testing.T) {
	ctx := t.Context()
	cfg := config.Default()
	cfg.StateDir = t.TempDir()
	st, err := store.Open(cfg.DataDB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	id, err := st.AddUser(ctx, "admin", "admin", "hash", "active", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	acc, err := accounts.New(st, "0123456789012345678901234567890101234567890123456789012345678901")
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := &deviceAccounts{
		ctx:   ctx,
		cfg:   cfg,
		log:   log,
		st:    st,
		acc:   acc,
		hub:   dashboard.NewHub(),
		users: map[int64]*deviceAccount{},
	}
	defer m.close()

	registerWebPushChannel(ctx, cfg, st, log, m)
	if len(m.extraChannels) != 1 {
		t.Fatalf("extraChannels = %d, want 1", len(m.extraChannels))
	}

	if _, err := m.server(ctx, id); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	a := m.users[id]
	m.mu.Unlock()
	if a == nil || a.notifier.Load() == nil {
		t.Fatal("account notifier not started")
	}
	found := false
	for _, ch := range a.notifier.Load().Channels() {
		if ch.Name() == notify.ChannelWebPush {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("web_push channel not registered; got %+v", a.notifier.Load().Channels())
	}

	// Open attention items reflect in manager.attentionCount without deadlocking.
	if got := m.attentionCount(ctx, id); got != 0 {
		t.Fatalf("initial attentionCount = %d, want 0", got)
	}
	now := time.Now()
	taskID, err := st.CreateSellTask(ctx, store.SellTask{
		UserID: id, Date: now.Format("2006-01-02"), Meal: "lunch",
		MinPaise: 2000, MaxPaise: 4000, CreatedAt: now, EndsAt: now.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.EndSellTask(ctx, taskID, store.TaskFailed, "no groups", now); err != nil {
		t.Fatal(err)
	}
	if got := m.attentionCount(ctx, id); got != 1 {
		t.Fatalf("attentionCount after failed task = %d, want 1", got)
	}
	if got := m.attentionCount(ctx, 9999); got != 0 {
		t.Fatalf("unknown user attentionCount = %d, want 0", got)
	}
}

func TestRegisterWebPushChannelBadConfigSkips(t *testing.T) {
	ctx := context.Background()
	cfg := config.Default()
	cfg.StateDir = t.TempDir()
	cfg.Push.VAPIDPublic = "only-public-set"
	cfg.Push.VAPIDPrivate = ""
	st, err := store.Open(cfg.DataDB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := &deviceAccounts{ctx: ctx, cfg: cfg, log: log, st: st, users: map[int64]*deviceAccount{}}
	registerWebPushChannel(ctx, cfg, st, log, m)
	if len(m.extraChannels) != 0 {
		t.Fatalf("bad push config should not register channel, got %d", len(m.extraChannels))
	}
}

func TestRegisterWebPushChannelWarnsOnVAPIDMismatch(t *testing.T) {
	ctx := context.Background()
	cfg := config.Default()
	cfg.StateDir = t.TempDir()
	st, err := store.Open(cfg.DataDB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	priv1, pub1, err := wp.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveVAPID(ctx, store.VAPIDKeys{Public: pub1, Private: priv1}, time.Now()); err != nil {
		t.Fatal(err)
	}
	priv2, pub2, err := wp.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}

	// Matching configured keys log no warning.
	var okBuf bytes.Buffer
	cfg.Push.VAPIDPublic = pub1
	cfg.Push.VAPIDPrivate = priv1
	m1 := &deviceAccounts{ctx: ctx, cfg: cfg, log: slog.New(slog.NewTextHandler(&okBuf, nil)), st: st, users: map[int64]*deviceAccount{}}
	registerWebPushChannel(ctx, cfg, st, m1.log, m1)
	if len(m1.extraChannels) != 1 {
		t.Fatalf("matching keys extraChannels = %d, want 1", len(m1.extraChannels))
	}
	if strings.Contains(okBuf.String(), "differ from the pair stored") {
		t.Fatalf("unexpected mismatch warning for matching keys: %q", okBuf.String())
	}

	// Differing configured keys warn and still register the configured keys.
	var warnBuf bytes.Buffer
	cfg.Push.VAPIDPublic = pub2
	cfg.Push.VAPIDPrivate = priv2
	m2 := &deviceAccounts{ctx: ctx, cfg: cfg, log: slog.New(slog.NewTextHandler(&warnBuf, nil)), st: st, users: map[int64]*deviceAccount{}}
	registerWebPushChannel(ctx, cfg, st, m2.log, m2)
	if len(m2.extraChannels) != 1 {
		t.Fatalf("mismatched keys extraChannels = %d, want 1", len(m2.extraChannels))
	}
	if !strings.Contains(warnBuf.String(), "differ from the pair stored") {
		t.Fatalf("expected VAPID mismatch warning, got %q", warnBuf.String())
	}
}

func TestDeviceAccountsCloseBlocksServer(t *testing.T) {
	ctx := t.Context()
	cfg := config.Default()
	cfg.StateDir = t.TempDir()
	st, err := store.Open(cfg.DataDB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	id, err := st.AddUser(ctx, "admin", "admin", "hash", "active", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	acc, err := accounts.New(st, "0123456789012345678901234567890101234567890123456789012345678901")
	if err != nil {
		t.Fatal(err)
	}
	m := &deviceAccounts{
		ctx:   ctx,
		cfg:   cfg,
		log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		st:    st,
		acc:   acc,
		hub:   dashboard.NewHub(),
		users: map[int64]*deviceAccount{},
	}
	if _, err := m.server(ctx, id); err != nil {
		t.Fatal(err)
	}
	m.close()

	if srv, err := m.server(ctx, id); err == nil || srv != nil {
		t.Fatalf("server() after close() = (%v, %v), want error", srv, err)
	}
	m.mu.Lock()
	remaining := len(m.users)
	m.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("users after close = %d, want 0", remaining)
	}
}
