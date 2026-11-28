package notify

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"messwa/internal/config"
	"messwa/internal/webpush"
)

// ChannelWebPush is the registered channel name for Web Push alerts.
const ChannelWebPush = "web_push"

const (
	maxPushNotifications = 3
	maxRecapLines        = 3
	maxRecapRunes        = 180
)

// WebPushSender delivers Web Push notifications and counts a user's active
// subscriptions. *webpush.Sender satisfies this interface.
type WebPushSender interface {
	Send(ctx context.Context, userID int64, msg webpush.Message) error
	CountSubscriptions(ctx context.Context, userID int64) (int, error)
}

// WebPushChannel delivers attention items and recaps via browser Web Push.
type WebPushChannel struct {
	sender     WebPushSender
	badgeCount func(ctx context.Context) int
}

var (
	_ Channel    = (*WebPushChannel)(nil)
	_ TextSender = (*WebPushChannel)(nil)
)

// NewWebPushChannel constructs a Web Push notification channel.
func NewWebPushChannel(sender WebPushSender, badgeCount func(ctx context.Context) int) *WebPushChannel {
	return &WebPushChannel{
		sender:     sender,
		badgeCount: badgeCount,
	}
}

func (c *WebPushChannel) Name() string { return ChannelWebPush }

// Enabled returns true because each device's push subscription is the opt-in.
func (c *WebPushChannel) Enabled(*config.Config) bool { return true }

// SupportsKind returns true for every kind, including "whatsapp", so push can
// warn the user when their WhatsApp link goes down.
func (c *WebPushChannel) SupportsKind(string) bool { return true }

func (c *WebPushChannel) Send(ctx context.Context, batch Batch) error {
	if c.sender == nil {
		return fmt.Errorf("%w: web push sender not configured", ErrChannelUnavailable)
	}
	entries := collapseEntries(batch.Items)
	if len(entries) == 0 {
		return nil
	}
	n, err := c.sender.CountSubscriptions(ctx, batch.UserID)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%w: no push devices", ErrChannelUnavailable)
	}

	badge := c.currentBadge(ctx)
	type plannedPush struct {
		msg webpush.Message
		ids []string
	}
	var planned []plannedPush
	if len(entries) <= maxPushNotifications {
		planned = make([]plannedPush, 0, len(entries))
		for _, e := range entries {
			planned = append(planned, plannedPush{
				msg: pushEntryMessage(e, badge),
				ids: e.ids,
			})
		}
	} else {
		planned = make([]plannedPush, 0, maxPushNotifications)
		planned = append(planned,
			plannedPush{msg: pushEntryMessage(entries[0], badge), ids: entries[0].ids},
			plannedPush{msg: pushEntryMessage(entries[1], badge), ids: entries[1].ids},
		)
		rest := entries[2:]
		var restIDs []string
		for _, e := range rest {
			restIDs = append(restIDs, e.ids...)
		}
		planned = append(planned, plannedPush{
			msg: webpush.Message{
				Title: fmt.Sprintf("%d more things need you", len(rest)),
				Body:  "Open messwa to see them all.",
				Tag:   "messwa-more",
				URL:   "./",
				Badge: badge,
				ID:    "messwa-more",
				Kind:  summaryKind(rest),
			},
			ids: restIDs,
		})
	}

	var (
		sentIDs   []string
		failedIDs []string
		errs      []error
	)
	for _, p := range planned {
		if err := noDevices(c.sender.Send(ctx, batch.UserID, p.msg)); err != nil {
			failedIDs = append(failedIDs, p.ids...)
			errs = append(errs, err)
			continue
		}
		sentIDs = append(sentIDs, p.ids...)
	}
	if len(errs) == 0 {
		return nil
	}
	joined := errors.Join(errs...)
	if len(sentIDs) == 0 {
		return joined
	}
	return &PartialError{
		Sent:   sentIDs,
		Failed: failedIDs,
		Err:    joined,
	}
}

// SendText implements TextSender for standalone notices like the weekly recap.
func (c *WebPushChannel) SendText(ctx context.Context, userID int64, text string) error {
	if c.sender == nil {
		return fmt.Errorf("%w: web push sender not configured", ErrChannelUnavailable)
	}
	body := recapBody(text)
	if body == "" {
		return nil
	}
	n, err := c.sender.CountSubscriptions(ctx, userID)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%w: no push devices", ErrChannelUnavailable)
	}
	return noDevices(c.sender.Send(ctx, userID, webpush.Message{
		Title: "messwa",
		Body:  body,
		Tag:   "messwa-recap",
		URL:   "./",
		Badge: c.currentBadge(ctx),
		ID:    "messwa-recap",
	}))
}

func (c *WebPushChannel) currentBadge(ctx context.Context) int {
	if c.badgeCount == nil {
		return 0
	}
	if b := c.badgeCount(ctx); b > 0 {
		return b
	}
	return 0
}

func pushEntryMessage(e formattedEntry, badge int) webpush.Message {
	title := cleanDetail(e.item.Title)
	if title == "" {
		title = "Alert"
	}
	return webpush.Message{
		Title: title,
		Body:  pushEntryBody(e),
		Tag:   e.id,
		URL:   pushItemURL(e.id),
		Badge: badge,
		ID:    e.id,
		Kind:  e.item.Kind,
	}
}

func pushEntryBody(e formattedEntry) string {
	meal := capWord(baseMeal(e.item.Meal))
	detail := cleanDetail(e.item.Detail)
	if e.postCount > 1 {
		detail = fmt.Sprintf("Failed in %d groups", e.postCount)
	}
	switch {
	case meal != "" && detail != "":
		return meal + " · " + detail
	case meal != "":
		return meal
	default:
		return detail
	}
}

// noDevices marks a push that reached no device as the channel being
// unavailable, so the dispatcher records it offline and retries it once a
// browser subscribes again instead of counting it as sent.
func noDevices(err error) error {
	if errors.Is(err, webpush.ErrNoDevices) {
		return fmt.Errorf("%w: %w", ErrChannelUnavailable, err)
	}
	return err
}

func pushItemURL(id string) string {
	if id == "" {
		return "./"
	}
	return "#attn-" + url.PathEscape(id)
}

func summaryKind(entries []formattedEntry) string {
	for _, e := range entries {
		if webpush.IsRedKind(e.item.Kind) {
			return e.item.Kind
		}
	}
	return ""
}

func recapBody(text string) string {
	var lines []string
	for _, raw := range strings.Split(text, "\n") {
		line := cleanLine(raw)
		if line == "" {
			continue
		}
		lines = append(lines, line)
		if len(lines) >= maxRecapLines {
			break
		}
	}
	out := strings.Join(lines, "\n")
	rs := []rune(out)
	if len(rs) > maxRecapRunes {
		out = strings.TrimSpace(string(rs[:maxRecapRunes-3])) + "..."
	}
	return out
}

func cleanLine(s string) string {
	s = strings.ReplaceAll(s, "\u2014", " - ")
	s = strings.ReplaceAll(s, "\u2013", " - ")
	return strings.Join(strings.Fields(s), " ")
}
