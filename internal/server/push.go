package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"connectrpc.com/connect"
	webpush "github.com/SherClockHolmes/webpush-go"

	v1 "github.com/gunnaringe/chores/gen/chores/v1"
	"github.com/gunnaringe/chores/web"
)

// pushSubscriber is the VAPID JWT "sub" claim. Push services don't verify
// it's deliverable — it's just a contact-of-last-resort the spec requires.
const pushSubscriber = "mailto:chores-app@localhost"

func (s *Server) getAppSetting(key string) (string, error) {
	var value string
	err := s.ro.QueryRow(`SELECT value FROM app_settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func (s *Server) setAppSetting(key, value string) error {
	_, err := s.db.Exec(
		`INSERT INTO app_settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`,
		key, value,
	)
	return err
}

// ensureVAPIDKeys loads the VAPID keypair from app_settings, generating and
// persisting one on first run. The keypair is stable for the life of the
// database: rotating it would invalidate every existing browser
// subscription, which would otherwise need re-subscribing anyway.
func (s *Server) ensureVAPIDKeys() error {
	pub, err := s.getAppSetting("vapid_public_key")
	if err != nil {
		return fmt.Errorf("load vapid_public_key: %w", err)
	}
	priv, err := s.getAppSetting("vapid_private_key")
	if err != nil {
		return fmt.Errorf("load vapid_private_key: %w", err)
	}
	if pub != "" && priv != "" {
		s.vapidPublicKey = pub
		s.vapidPrivateKey = priv
		return nil
	}

	newPriv, newPub, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		return fmt.Errorf("generate VAPID keys: %w", err)
	}
	if err := s.setAppSetting("vapid_public_key", newPub); err != nil {
		return fmt.Errorf("save vapid_public_key: %w", err)
	}
	if err := s.setAppSetting("vapid_private_key", newPriv); err != nil {
		return fmt.Errorf("save vapid_private_key: %w", err)
	}
	s.vapidPublicKey = newPub
	s.vapidPrivateKey = newPriv
	return nil
}

func (s *Server) GetPushConfig(ctx context.Context, _ *connect.Request[v1.GetPushConfigRequest]) (*connect.Response[v1.GetPushConfigResponse], error) {
	return connect.NewResponse(&v1.GetPushConfigResponse{VapidPublicKey: s.vapidPublicKey}), nil
}

func (s *Server) SubscribeToPush(ctx context.Context, req *connect.Request[v1.SubscribeToPushRequest]) (*connect.Response[v1.SubscribeToPushResponse], error) {
	userID := req.Msg.GetUserId()
	sub := req.Msg.GetSubscription()
	if userID == "" || sub.GetEndpoint() == "" || sub.GetP256Dh() == "" || sub.GetAuth() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("user_id and a complete subscription are required"))
	}
	if err := validatePushEndpoint(sub.GetEndpoint()); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	user, err := s.getUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	if err := s.requireMembership(ctx, user.FamilyId); err != nil {
		return nil, err
	}
	if err := s.requireSelfOrParent(ctx, user.FamilyId, userID); err != nil {
		return nil, err
	}

	// Re-subscribing an endpoint that is already stored moves it to this
	// user only when the request also carries that subscription's keys.
	// Those keys live only in the browser that created the subscription,
	// so the same device switching account (or family) still works, while
	// someone who merely learned the endpoint URL can't redirect another
	// family's device to their own notifications. The one exception is the
	// same user re-registering with fresh keys, which is just a refresh.
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO push_subscriptions (id, user_id, family_id, endpoint, p256dh, auth, created_at, lang)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (endpoint) DO UPDATE SET user_id = excluded.user_id, family_id = excluded.family_id,
		   p256dh = excluded.p256dh, auth = excluded.auth, lang = excluded.lang
		 WHERE (push_subscriptions.p256dh = excluded.p256dh AND push_subscriptions.auth = excluded.auth)
		    OR push_subscriptions.user_id = excluded.user_id`,
		newID(), userID, user.FamilyId, sub.GetEndpoint(), sub.GetP256Dh(), sub.GetAuth(), formatTime(nowUTC()),
		pushLang(req.Msg.GetLang()),
	)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("save push subscription: %w", err))
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("this push endpoint is registered with different keys"))
	}
	return connect.NewResponse(&v1.SubscribeToPushResponse{}), nil
}

func (s *Server) UnsubscribeFromPush(ctx context.Context, req *connect.Request[v1.UnsubscribeFromPushRequest]) (*connect.Response[v1.UnsubscribeFromPushResponse], error) {
	endpoint := req.Msg.GetEndpoint()
	if endpoint == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("endpoint is required"))
	}
	identity, ok := s.currentIdentity(ctx)
	if !ok {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("login required"))
	}
	// Only the subscription's own user, or a parent in its family, may
	// remove it. Anything else is a silent no-op rather than an error, so
	// the response doesn't reveal whether someone else's endpoint exists.
	if _, err := s.db.ExecContext(ctx, `
		DELETE FROM push_subscriptions WHERE endpoint = ? AND (
			user_id IN (SELECT id FROM users WHERE auth_subject = ?)
			OR family_id IN (SELECT family_id FROM users WHERE auth_subject = ? AND role = 'parent')
		)`, endpoint, identity.Sub, identity.Sub); err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("remove push subscription: %w", err))
	}
	return connect.NewResponse(&v1.UnsubscribeFromPushResponse{}), nil
}

// actingUserID returns the user row the caller's login identity is bound to
// within familyID, or "" if there is none — either a dashboard-authorized
// request (which has no login identity at all; CompleteTask/UncompleteTask
// are both dashboard-allowed) or a login not bound to this family — used to
// exclude the person who just completed a task from their own "task
// completed" notification.
func (s *Server) actingUserID(ctx context.Context, familyID string) string {
	identity, ok := s.currentIdentity(ctx)
	if !ok {
		return ""
	}
	user, err := s.boundUserInFamily(ctx, identity, familyID)
	if err != nil || user == nil {
		return ""
	}
	return user.Id
}

// notifyTaskCompleted pushes a "task completed" notification to every other
// device in the family that has subscribed, best-effort: a delivery failure
// here never affects the CompleteTask response, since by the time this runs
// the completion is already recorded. Runs on s.background, so it
// takes plain values rather than a request-scoped context (which would be
// canceled the moment the handler returns).
func (s *Server) notifyTaskCompleted(familyID, excludeUserID, childName, taskTitle string, amountCents int64) {
	s.push(func(lang string) map[string]string {
		return pushMessage(lang, childName, taskTitle, amountCents)
	}, `family_id = ? AND user_id != ?`, familyID, excludeUserID)
}

// notifyTaskClaimed tells the parents that a tick waits for their approval,
// and notifyTaskApproved tells the child it was given. A tick sent back is
// silent, like a deduction. Both run on s.background.
func (s *Server) notifyTaskClaimed(familyID, childName, taskTitle string, amountCents int64) {
	s.push(func(lang string) map[string]string {
		return claimedMessage(lang, childName, taskTitle, amountCents)
	}, `user_id IN (SELECT id FROM users WHERE family_id = ? AND role = 'parent')`, familyID)
}

func (s *Server) notifyTaskApproved(childID, taskTitle string, amountCents int64) {
	s.push(func(lang string) map[string]string {
		return approvedMessage(lang, taskTitle, amountCents)
	}, `user_id = ?`, childID)
}

// notifyBonus tells a child's own devices about a bonus. Deductions send
// nothing: that is news for a parent to give in person. Runs on
// s.background, like notifyTaskCompleted.
func (s *Server) notifyBonus(childID, note string, amountCents int64) {
	s.push(func(lang string) map[string]string {
		return bonusMessage(lang, note, amountCents)
	}, `user_id = ?`, childID)
}

// push sends every subscription matching where the message build returns for
// its language.
func (s *Server) push(build func(lang string) map[string]string, where string, args ...any) {
	if s.vapidPublicKey == "" || s.vapidPrivateKey == "" {
		return
	}

	rows, err := s.ro.Query(`SELECT id, endpoint, p256dh, auth, lang FROM push_subscriptions WHERE `+where, args...)
	if err != nil {
		log.Printf("push: query subscriptions: %v", err)
		return
	}
	type target struct{ id, endpoint, p256dh, auth, lang string }
	var targets []target
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.id, &t.endpoint, &t.p256dh, &t.auth, &t.lang); err != nil {
			log.Printf("push: scan subscription: %v", err)
			continue
		}
		targets = append(targets, t)
	}
	rows.Close()

	for _, t := range targets {
		payload, err := json.Marshal(build(t.lang))
		if err != nil {
			log.Printf("push: build payload: %v", err)
			return
		}
		resp, err := webpush.SendNotification(payload, &webpush.Subscription{
			Endpoint: t.endpoint,
			Keys:     webpush.Keys{P256dh: t.p256dh, Auth: t.auth},
		}, &webpush.Options{
			Subscriber:      pushSubscriber,
			VAPIDPublicKey:  s.vapidPublicKey,
			VAPIDPrivateKey: s.vapidPrivateKey,
			TTL:             30,
			HTTPClient:      s.pushClient,
		})
		if err != nil {
			log.Printf("push: send to subscription %s: %v", t.id, err)
			continue
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusGone || resp.StatusCode == http.StatusNotFound {
			// The push service says this subscription no longer exists
			// (browser unsubscribed, or it expired) — stop trying it.
			if _, err := s.db.Exec(`DELETE FROM push_subscriptions WHERE id = ?`, t.id); err != nil {
				log.Printf("push: remove stale subscription %s: %v", t.id, err)
			}
		}
	}
}

// pushTexts is every notification's wording per UI language, the same
// four web/i18n.js has. Each device is written to in the language it
// subscribed with, since one family can have devices set to different ones.
var pushTexts = map[string]struct {
	body              string // child name, task title, amount
	bonus             string // amount
	claimed           string // child name, task title, amount
	approved          string // task title, amount
	decimal, thousand string
}{
	"en": {"%s completed \u201c%s\u201d (%s)", "You got a bonus of %s", "%s did \u201c%s\u201d (%s). Do you approve?", "\u201c%s\u201d was approved (%s)", ".", ","},
	"nb": {"%s fullførte \u00ab%s\u00bb (%s)", "Du fikk en bonus på %s", "%s har gjort \u00ab%s\u00bb (%s). Godkjenner du?", "\u00ab%s\u00bb er godkjent (%s)", ",", "\u00a0"},
	"nn": {"%s fullførte \u00ab%s\u00bb (%s)", "Du fekk ein bonus på %s", "%s har gjort \u00ab%s\u00bb (%s). Godkjenner du?", "\u00ab%s\u00bb er godkjend (%s)", ",", "\u00a0"},
	"sv": {"%s slutförde \u201d%s\u201d (%s)", "Du fick en bonus på %s", "%s har gjort \u201d%s\u201d (%s). Godkänner du?", "\u201d%s\u201d är godkänd (%s)", ",", "\u00a0"},
}

// pushLang normalizes a subscription's language to one pushTexts knows,
// with "" standing for English.
func pushLang(lang string) string {
	if _, ok := pushTexts[lang]; ok && lang != "en" {
		return lang
	}
	return ""
}

// pushMessage builds one device's notification. No currency symbol: which
// one (if any) to show is a per-device display preference that never
// reaches the server (see formatMoney() in web/app/helpers.js).
func pushMessage(lang, childName, taskTitle string, amountCents int64) map[string]string {
	texts, ok := pushTexts[lang]
	if !ok {
		lang, texts = "en", pushTexts["en"]
	}
	return map[string]string{
		"title": web.AppName(lang),
		"body":  fmt.Sprintf(texts.body, childName, taskTitle, formatCents(amountCents, texts.decimal, texts.thousand)),
	}
}

func claimedMessage(lang, childName, taskTitle string, amountCents int64) map[string]string {
	texts, ok := pushTexts[lang]
	if !ok {
		lang, texts = "en", pushTexts["en"]
	}
	return map[string]string{
		"title": web.AppName(lang),
		"body":  fmt.Sprintf(texts.claimed, childName, taskTitle, formatCents(amountCents, texts.decimal, texts.thousand)),
	}
}

func approvedMessage(lang, taskTitle string, amountCents int64) map[string]string {
	texts, ok := pushTexts[lang]
	if !ok {
		lang, texts = "en", pushTexts["en"]
	}
	return map[string]string{
		"title": web.AppName(lang),
		"body":  fmt.Sprintf(texts.approved, taskTitle, formatCents(amountCents, texts.decimal, texts.thousand)),
	}
}

// bonusMessage builds one device's "you got a bonus" notification, ending
// with the parent's reason when there is one.
func bonusMessage(lang, note string, amountCents int64) map[string]string {
	texts, ok := pushTexts[lang]
	if !ok {
		lang, texts = "en", pushTexts["en"]
	}
	body := fmt.Sprintf(texts.bonus, formatCents(amountCents, texts.decimal, texts.thousand))
	if note != "" {
		body += ": " + note
	}
	return map[string]string{"title": web.AppName(lang), "body": body}
}

// formatCents renders cents with two decimals and grouped thousands, the
// way the UI's money() does through toLocaleString.
func formatCents(cents int64, decimal, thousand string) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	whole := strconv.FormatInt(cents/100, 10)
	var b strings.Builder
	for i, r := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteString(thousand)
		}
		b.WriteRune(r)
	}
	return fmt.Sprintf("%s%s%s%02d", sign, b.String(), decimal, cents%100)
}
