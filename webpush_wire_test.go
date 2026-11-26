package main

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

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
