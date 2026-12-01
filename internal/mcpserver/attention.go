package mcpserver

import (
	"context"
	"crypto/sha256"
	"fmt"
	"messwa/internal/store"
	"sort"
	"strings"
	"time"
)

// AttentionItem is one problem the seller has to act on. Kind is one of
// delivery, payment, refund, blocked, schedule, post, rule or whatsapp, so the dashboard
// can tag and colour it without matching on Title.
type AttentionItem struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Title      string `json:"title"`
	Detail     string `json:"detail"`
	Date       string `json:"date,omitempty"`
	Meal       string `json:"meal,omitempty"`
	Task       int64  `json:"task,omitempty"`
	Account    bool   `json:"account,omitempty"`
	Resolvable bool   `json:"resolvable"`
	// Rule is the recurring rule a rule item is about.
	Rule int64 `json:"rule,omitempty"`
	// Buyer is the key of the buyer a refund or payment item is about, as the sale
	// view's buyers carry it, so the dashboard opens that buyer's sheet.
	Buyer string `json:"buyer,omitempty"`
	// Group and GroupName identify the group a failed post item was for.
	Group     string `json:"group,omitempty"`
	GroupName string `json:"group_name,omitempty"`
	// Amount is the refund due in rupees on a refund item, or the price
	// assumed on a payment item.
	Amount float64 `json:"amount,omitempty"`
	// Phone is the buyer's phone on a refund or payment item, when known.
	Phone string `json:"phone,omitempty"`
}

func (s *Server) Attention(ctx context.Context, user int64) ([]AttentionItem, error) {
	resolved, err := s.st.AttentionResolved(ctx, user)
	if err != nil {
		return nil, err
	}
	out := []AttentionItem{}
	addID := func(id, kind, title, detail, date, meal string, task int64, account, resolvable bool) {
		if !resolved[id] {
			out = append(out, AttentionItem{ID: id, Kind: kind, Title: title, Detail: detail, Date: date, Meal: meal, Task: task, Account: account, Resolvable: resolvable})
		}
	}
	add := func(kind, key, title, detail, date, meal string, task int64, account, resolvable bool) {
		addID(fmt.Sprintf("%x", sha256.Sum256([]byte(key+"|"+detail))), kind, title, detail, date, meal, task, account, resolvable)
	}
	ds, err := s.Deliveries(ctx)
	if err != nil {
		return nil, err
	}
	for _, d := range ds {
		if d.State == "sending" {
			detail := "They paid, but the QR may not have reached them. Ask before you resend it."
			if d.PaymentKind == store.PaidUnreadable {
				detail = "The QR may not have reached them, and WhatsApp didn't show how much they paid. Check your UPI app, then ask before you resend it."
			}
			add("delivery", "delivery:"+d.Date+d.Meal, "Check QR delivery", detail, d.Date, d.Meal, d.TaskID, false, true)
		}
		// The QR went out for a WhatsApp Pay message with no amount; only
		// your UPI app can say whether the money came.
		// A send still in doubt has the delivery item above instead, so one
		// sale raises one alert.
		if d.PaymentKind == store.PaidUnreadable && d.State == "sent" {
			p := s.person(ctx, d.Peer, d.PeerAlt, d.BuyerName)
			who := firstOf(p.Name, p.Phone, d.Peer)
			// The ID leaves out the detail, which names the buyer: a name
			// that changes later must not bring back a dismissed check.
			id := fmt.Sprintf("%x", sha256.Sum256([]byte("payment:"+d.Date+"|"+d.Meal+"|"+d.Peer+"|"+d.Amount)))
			n := len(out)
			addID(id, "payment", "Check payment",
				fmt.Sprintf("%s got the QR for ₹%s, but WhatsApp didn't show how much they paid. Check your UPI app.", who, strings.TrimSuffix(d.Amount, ".00")),
				d.Date, d.Meal, d.TaskID, false, true)
			if len(out) > n {
				out[n].Buyer = firstOf(p.Phone, d.Peer)
				out[n].Amount = rupeesStr(d.Amount)
				out[n].Phone = p.Phone
			}
		}
	}
	tasks, err := s.st.SellTasks(ctx, time.Time{})
	if err != nil {
		return nil, err
	}
	var groupNames map[string]string
	groupNamesLoaded := false
	active := false
	for _, t := range tasks {
		if t.State == store.TaskActive {
			active = true
		}
		bs, err := s.st.SellTaskBuyers(ctx, t.ID)
		if err != nil {
			return nil, err
		}
		for _, b := range bs {
			if b.Refund == store.RefundUnknown {
				n := len(out)
				// The ID leaves out the detail, which names the buyer, so a
				// rename doesn't bring back a dismissed refund.
				key := fmt.Sprintf("refund:%d:%s|unknown", t.ID, b.Peer)
				addID(fmt.Sprintf("%x", sha256.Sum256([]byte(key))), "refund", "Refund due", fmt.Sprintf("Send what they paid back to %s, unless they got the meal. WhatsApp didn't show the amount; check your UPI app.", s.attentionWho(ctx, b)), t.Date, t.Meal, t.ID, false, true)
				if len(out) > n {
					p := s.person(ctx, b.Peer, b.Alt, "")
					out[n].Buyer = firstOf(p.Phone, b.Peer)
					out[n].Phone = p.Phone
				}
			}
			if amt := rupeesStr(b.Refund); amt > 0 {
				n := len(out)
				add("refund", fmt.Sprintf("refund:%d:%s", t.ID, b.Peer), "Refund due", fmt.Sprintf("Send ₹%s back to %s, unless they got the meal.", b.Refund, s.attentionWho(ctx, b)), t.Date, t.Meal, t.ID, false, true)
				if len(out) > n {
					p := s.person(ctx, b.Peer, b.Alt, "")
					out[n].Buyer = firstOf(p.Phone, b.Peer)
					out[n].Amount = amt
					out[n].Phone = p.Phone
				}
			}
		}
		if t.State == store.TaskFailed {
			add("blocked", fmt.Sprintf("task:%d", t.ID), "Sale blocked", t.Detail, t.Date, t.Meal, t.ID, false, true)
		}
		if t.State == store.TaskActive {
			posts, err := s.st.SellTaskOffers(ctx, t.ID)
			if err != nil {
				return nil, err
			}
			latest := map[string]store.SellOffer{}
			for _, p := range posts {
				if old, ok := latest[p.Group]; !ok || p.Seq > old.Seq {
					latest[p.Group] = p
				}
			}
			// In group order, so cards don't shuffle between refreshes.
			groups := make([]string, 0, len(latest))
			for g := range latest {
				groups = append(groups, g)
			}
			sort.Strings(groups)
			for _, group := range groups {
				p := latest[group]
				if p.State == store.OfferFailed {
					n := len(out)
					add("post", fmt.Sprintf("post:%d:%s:%d", t.ID, group, p.Seq), "Offer didn't post", p.Error, t.Date, t.Meal, t.ID, false, false)
					if len(out) > n {
						if !groupNamesLoaded {
							groupNames, _ = s.st.GroupNames(ctx)
							groupNamesLoaded = true
						}
						out[n].Group = group
						out[n].GroupName = groupNames[group]
					}
				}
			}
		}
	}
	schedules, err := s.st.SellSchedules(ctx, time.Time{})
	if err != nil {
		return nil, err
	}
	for _, sc := range schedules {
		if sc.State == store.ScheduleWaiting {
			active = true
		}
		if sc.State == store.ScheduleFailed {
			add("schedule", fmt.Sprintf("schedule:%d", sc.ID), "Schedule failed", sc.Detail, sc.Date, sc.Meal, 0, false, true)
		}
	}
	rules, err := s.RecurringRules(ctx, user)
	if err != nil {
		return nil, err
	}
	for _, r := range rules {
		if !r.Enabled || r.LastError == "" {
			continue
		}
		key := fmt.Sprintf("rule:%d:%d|%s", r.ID, r.Revision, r.LastError)
		id := fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
		if !resolved[id] {
			out = append(out, AttentionItem{ID: id, Kind: "rule", Rule: r.ID, Title: "Recurring rule needs a look", Detail: r.Name + ": " + r.LastError, Resolvable: true})
		}
	}
	if active && s.Device != nil {
		if status, ok := s.Device.Status().(map[string]any); ok && status["connected"] == false {
			add("whatsapp", "whatsapp", "WhatsApp disconnected", "", "", "", 0, true, false)
		}
	}
	return out, nil
}

// attentionWho names a buyer the way the sale sheet does: the name you gave
// them, then their contact or push name, then their number.
func (s *Server) attentionWho(ctx context.Context, b store.SellBuyer) string {
	if b.Name != "" {
		return b.Name
	}
	p := s.person(ctx, b.Peer, b.Alt, "")
	if p.Name != "" {
		return p.Name
	}
	if p.Phone != "" {
		return p.Phone
	}
	return b.Peer
}

func (s *Server) ResolveAttention(ctx context.Context, user int64, id, kind string) error {
	return s.st.ResolveAttention(ctx, user, id, kind, s.now())
}
func (s *Server) ResolvedAttentionCount(ctx context.Context, user int64, kind string, since int64) (int, error) {
	return s.st.ResolvedAttentionCount(ctx, user, kind, since)
}
func (s *Server) PingHomeVisit(ctx context.Context, user int64) (int64, error) {
	return s.st.PingHomeVisit(ctx, user, s.now())
}
func (s *Server) HomeVisitSince(ctx context.Context, user int64) (int64, error) {
	return s.st.HomeVisitSince(ctx, user)
}
func (s *Server) AttentionSale(ctx context.Context, id int64) (*SaleView, error) {
	t, err := s.st.GetSellTask(ctx, id)
	if err != nil || t == nil {
		return nil, err
	}
	v, err := s.saleView(ctx, *t, s.now())
	return &v, err
}
