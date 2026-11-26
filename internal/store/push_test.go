package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestPushVAPID(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	got, err := st.VAPID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Public != "" || got.Private != "" {
		t.Fatalf("expected empty VAPID initially, got %+v", got)
	}

	first := VAPIDKeys{Public: "pub-1", Private: "priv-1"}
	saved, err := st.SaveVAPID(ctx, first, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if saved != first {
		t.Fatalf("SaveVAPID = %+v, want %+v", saved, first)
	}

	// Second SaveVAPID keeps the existing pair so concurrent callers agree.
	second := VAPIDKeys{Public: "pub-2", Private: "priv-2"}
	saved, err = st.SaveVAPID(ctx, second, time.Unix(1700000100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if saved != first {
		t.Fatalf("second SaveVAPID overwrote keys: got %+v, want %+v", saved, first)
	}
}

func TestPushSubscriptions(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	t0 := time.Unix(1700000000, 0)
	t1 := time.Unix(1700000500, 0)
	t2 := time.Unix(1700001000, 0)

	sub1 := PushSubscription{
		UserID:    1,
		Endpoint:  "https://push.example/ep1",
		P256dh:    "p256-a",
		Auth:      "auth-a",
		UserAgent: "Browser/1",
		CreatedAt: t0,
	}
	if err := st.UpsertPushSubscription(ctx, sub1); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertPushSubscription(ctx, PushSubscription{
		UserID:    1,
		Endpoint:  "https://push.example/ep2",
		P256dh:    "p256-b",
		Auth:      "auth-b",
		UserAgent: "Browser/2",
		CreatedAt: t1,
	}); err != nil {
		t.Fatal(err)
	}

	if n, err := st.CountPushSubscriptions(ctx, 1); err != nil || n != 2 {
		t.Fatalf("count user 1 = %d, %v", n, err)
	}
	if err := st.MarkPushSubscriptionOK(ctx, sub1.Endpoint, t1); err != nil {
		t.Fatal(err)
	}
	list, err := st.PushSubscriptions(ctx, 1)
	if err != nil || len(list) != 2 {
		t.Fatalf("list user 1 = %+v, %v", list, err)
	}
	if list[0].Endpoint != sub1.Endpoint || !list[0].LastOKAt.Equal(t1) || !list[1].LastOKAt.IsZero() {
		t.Fatalf("unexpected list state: %+v", list)
	}

	// Re-subscribing the same endpoint for the same user keeps created_at and last_ok_at.
	if err := st.UpsertPushSubscription(ctx, PushSubscription{
		UserID:    1,
		Endpoint:  sub1.Endpoint,
		P256dh:    "p256-a2",
		Auth:      "auth-a2",
		UserAgent: "Browser/1.1",
		CreatedAt: t2,
	}); err != nil {
		t.Fatal(err)
	}
	list, _ = st.PushSubscriptions(ctx, 1)
	if list[0].P256dh != "p256-a2" || list[0].UserAgent != "Browser/1.1" || !list[0].CreatedAt.Equal(t0) || !list[0].LastOKAt.Equal(t1) {
		t.Fatalf("same-user upsert: %+v", list[0])
	}

	// Shared browser sign-in switch: endpoint moves from user 1 to user 2.
	if err := st.UpsertPushSubscription(ctx, PushSubscription{
		UserID:    2,
		Endpoint:  sub1.Endpoint,
		P256dh:    "p256-u2",
		Auth:      "auth-u2",
		UserAgent: "Browser/2",
		CreatedAt: t2,
	}); err != nil {
		t.Fatal(err)
	}
	if n, _ := st.CountPushSubscriptions(ctx, 1); n != 1 {
		t.Fatalf("user 1 count after move = %d, want 1", n)
	}
	if n, _ := st.CountPushSubscriptions(ctx, 2); n != 1 {
		t.Fatalf("user 2 count after move = %d, want 1", n)
	}
	u2, _ := st.PushSubscriptions(ctx, 2)
	if len(u2) != 1 || u2[0].UserID != 2 || u2[0].P256dh != "p256-u2" || !u2[0].CreatedAt.Equal(t2) || !u2[0].LastOKAt.IsZero() {
		t.Fatalf("moved sub = %+v", u2)
	}

	// User-scoped delete cannot remove another user's endpoint.
	if err := st.DeletePushSubscription(ctx, 1, sub1.Endpoint); err != nil {
		t.Fatal(err)
	}
	if n, _ := st.CountPushSubscriptions(ctx, 2); n != 1 {
		t.Fatalf("user 1 deleted user 2's subscription")
	}
	// Owner can delete their own endpoint.
	if err := st.DeletePushSubscription(ctx, 2, sub1.Endpoint); err != nil {
		t.Fatal(err)
	}
	if n, _ := st.CountPushSubscriptions(ctx, 2); n != 0 {
		t.Fatalf("user 2 count after delete = %d, want 0", n)
	}

	// Unscoped prune removes regardless of owner.
	if err := st.PrunePushSubscription(ctx, "https://push.example/ep2"); err != nil {
		t.Fatal(err)
	}
	if n, _ := st.CountPushSubscriptions(ctx, 1); n != 0 {
		t.Fatalf("user 1 count after prune = %d, want 0", n)
	}
}

func TestPushSharedAcrossPrivateStores(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	root, err := Open(filepath.Join(dir, "root.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	priv, err := OpenPrivate(filepath.Join(dir, "user-2.db"), root)
	if err != nil {
		t.Fatal(err)
	}
	defer priv.Close()

	keys := VAPIDKeys{Public: "shared-pub", Private: "shared-priv"}
	if _, err := root.SaveVAPID(ctx, keys, time.Now()); err != nil {
		t.Fatal(err)
	}
	got, err := priv.VAPID(ctx)
	if err != nil || got != keys {
		t.Fatalf("private store VAPID = %+v, %v; want %+v", got, err, keys)
	}

	ep := "https://push.example/shared-browser"
	if err := root.UpsertPushSubscription(ctx, PushSubscription{UserID: 1, Endpoint: ep, P256dh: "k1", Auth: "a1"}); err != nil {
		t.Fatal(err)
	}
	if err := priv.UpsertPushSubscription(ctx, PushSubscription{UserID: 2, Endpoint: ep, P256dh: "k2", Auth: "a2"}); err != nil {
		t.Fatal(err)
	}
	if n, _ := root.CountPushSubscriptions(ctx, 1); n != 0 {
		t.Fatalf("user 1 still owns moved endpoint: count=%d", n)
	}
	if n, _ := root.CountPushSubscriptions(ctx, 2); n != 1 {
		t.Fatalf("root store does not see user 2 endpoint: count=%d", n)
	}
}
