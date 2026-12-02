package modules

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"

	"argo/internal/core"
	"argo/internal/text"
)

// Zombies: remove deleted accounts from a chat. With API_ID and API_HASH set the members of the
// chat are listed through MTProto, so deleted accounts nobody has seen write are found too. Without them (or when the
// list can't be had) the sweep goes through the people the bot has seen in the chat and asks Telegram about each one.

const (
	deletedName = "Deleted Account"
	maxChecked  = 5000
)

// zombiePause is the pause between Telegram calls, to stay far from the flood limits.
var zombiePause = 60 * time.Millisecond

var (
	zombiesRunning sync.Map // chat id -> struct{}
	zombieTasks    sync.WaitGroup
)

func registerZombies(r *core.Router) { r.Command(cmdZombies, "zombies") }

func isDeletedName(first string) bool {
	return strings.EqualFold(strings.TrimSpace(first), deletedName)
}

func zombiePresent(m *gotgbot.MergedChatMember) bool {
	if m.Status == "restricted" {
		return m.IsMember
	}
	return m.Status == "member"
}

// goneAccount: Telegram's answer for an account it no longer knows ("user not found" and friends). A deleted account is
// often answered this way instead of with a "Deleted Account" name.
func goneAccount(err error) bool {
	tg := core.TgError(err)
	if tg == nil || tg.Code != 400 {
		return false
	}
	d := strings.ToLower(tg.Description)
	return strings.Contains(d, "user not found") || strings.Contains(d, "user_id_invalid") ||
		strings.Contains(d, "participant_id_invalid") || strings.Contains(d, "user is deleted")
}

// scanDeleted: which of the people I know are deleted accounts still in the chat, going by what Telegram says about each.
// An account Telegram no longer knows counts as deleted too (removing it is harmless if it was not in the chat).
func scanDeleted(ctx context.Context, c *core.Ctx, chatID int64, ids []int64) []int64 {
	var deleted []int64
	unreadable, gone := 0, 0
	for _, id := range ids {
		if ctx.Err() != nil {
			slog.Warn("Zombies: scan stopped", "chat", chatID, "err", ctx.Err())
			break
		}
		var cm gotgbot.ChatMember
		var err error
		for attempt := 0; attempt < 3; attempt++ {
			cm, err = c.Bot.GetChatMemberWithContext(ctx, chatID, id, nil)
			wait := retryAfter(err)
			if err == nil || wait == 0 {
				break
			}
			sleepFor(wait)
		}
		if err != nil {
			if goneAccount(err) {
				deleted = append(deleted, id)
			} else {
				unreadable++
				slog.Info("Zombies: unreadable", "user", id, "chat", chatID, "err", err)
			}
			sleepFor(zombiePause)
			continue
		}
		m := cm.MergeChatMember()
		present := zombiePresent(&m)
		if !present {
			gone++ // known to me, but no longer in the chat
		}
		name := strings.TrimSpace(m.User.FirstName)
		if present && (name == "" || isDeletedName(name)) {
			deleted = append(deleted, id)
		} else if strings.Contains(strings.ToLower(name), "delet") {
			slog.Info("Zombies: odd account", "user", id, "chat", chatID, "name", name, "status", m.Status)
		}
		sleepFor(zombiePause)
	}
	slog.Info("Zombies: checked", "chat", chatID, "checked", len(ids), "unreadable", unreadable, "gone", gone, "found", len(deleted))
	return deleted
}

func sweepZombies(c *core.Ctx, progress *gotgbot.Message, ids []int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	chatID := c.Msg.Chat.Id
	found, removed, failed := 0, 0, 0
	var reasons []string
	seen := map[string]bool{}
	func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("Zombie sweep failed", "chat", chatID, "panic", r)
			}
		}()
		var deleted []int64
		listCtx, stop := context.WithTimeout(ctx, 90*time.Second) // a stuck MTProto listing must not hold the sweep forever
		listed, ok := c.App.ChatMembers(listCtx, chatID)
		stop()
		if ok {
			for _, m := range listed {
				if m.Deleted {
					deleted = append(deleted, m.ID)
				}
			}
			slog.Info("Zombies: members listed", "chat", chatID, "members", len(listed), "deleted", len(deleted))
		} else {
			deleted = scanDeleted(ctx, c, chatID, ids)
		}
		found = len(deleted)
		for _, id := range deleted {
			_, err := c.Bot.BanChatMemberWithContext(ctx, chatID, id, nil)
			if err == nil {
				_, err = c.Bot.UnbanChatMemberWithContext(ctx, chatID, id, &gotgbot.UnbanChatMemberOpts{OnlyIfBanned: true})
			}
			err = c.Perform(err)
			var gone *core.ModerationError
			if errors.As(err, &gone) && gone.Msg == c.T("common.that_user_isn_t_in_this") {
				found-- // Telegram knows no such member: nothing to remove, not a failure
				sleepFor(zombiePause)
				continue
			}
			if err == nil {
				removed++
			} else {
				failed++
				reason := err.Error()
				var me *core.ModerationError
				if errors.As(err, &me) {
					reason = me.Msg
				} else if tg := core.TgError(err); tg != nil {
					reason = tg.Description
				}
				if !seen[reason] {
					seen[reason] = true
					reasons = append(reasons, reason)
				}
				slog.Warn("Zombies: could not remove", "user", id, "chat", chatID, "reason", reason)
				if failed >= 3 && removed == 0 {
					break // the same refusal every time: stop instead of hammering Telegram
				}
			}
			sleepFor(zombiePause)
		}
	}()
	zombiesRunning.Delete(chatID)

	var msg string
	if found == 0 {
		msg = c.T("zombies.no_deleted_accounts_found")
	} else {
		msg = c.T("zombies.removed_deleted_account", core.V{"removed": removed, "noun": c.L.PluralTag("zombies.noun", removed)})
		if failed > 0 {
			escaped := make([]string, len(reasons))
			for i, r := range reasons {
				escaped[i] = text.Esc(r)
			}
			msg += c.T("zombies.i_couldn_t_remove", core.V{"failed": failed}) + strings.Join(escaped, "; ")
		}
	}
	if progress == nil || c.EditSent(progress, msg, nil) != nil {
		_ = c.SayTo(chatID, msg)
	}
}

func cmdZombies(c *core.Ctx) error {
	if c.BeginChatCommand(core.AuthorizeOpts{}) == nil {
		return nil
	}
	chatID := c.Msg.Chat.Id
	if _, busy := zombiesRunning.LoadOrStore(chatID, struct{}{}); busy {
		c.Say(c.T("zombies.i_m_already_checking_this_chat"))
		return nil
	}
	ids, err := c.App.UsersIn(c.Ctx, chatID)
	if err != nil {
		zombiesRunning.Delete(chatID)
		return err
	}
	if len(ids) > maxChecked {
		ids = ids[:maxChecked]
	}
	if len(ids) == 0 && !c.App.MTProtoConfigured() {
		zombiesRunning.Delete(chatID)
		c.Say(c.T("zombies.i_haven_t_seen_anyone_in"))
		return nil
	}
	progress, _ := c.ReplyText(c.T("zombies.looking_for_deleted_accounts_this_can"))
	zombieTasks.Add(1)
	go func() {
		defer zombieTasks.Done()
		detached := *c // the request is over when this runs: its context is cancelled
		detached.Ctx = context.Background()
		sweepZombies(&detached, progress, ids)
	}()
	return nil
}
