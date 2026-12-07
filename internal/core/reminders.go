package core

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
)

// Reminders: messages an admin sets up once and the bot posts again every few hours.

const (
	MinReminderHours = 1
	MaxReminderHours = 24
	MaxReminders     = 5 // per chat

	ReminderSweepEvery = 30 * time.Second
	// A reminder that could not be posted this many times in a row is dropped: the bot was removed from the chat or
	// lost the right to write there.
	ReminderGiveUpAfter = 5
)

type dueReminder struct {
	chatID                 int64
	name, content, mt, mid string
	hours, failures        int
	next                   *time.Time
}

// SweepReminders posts what is due, once each, and plans the next time.
func (a *App) SweepReminders(ctx context.Context, bot *gotgbot.Bot) error {
	rows, err := a.DB.Pool.Query(ctx, `SELECT chat_id, name, content, COALESCE(media_type, ''), COALESCE(media_file_id, ''),
every_hours, failures, next_at FROM reminders WHERE next_at IS NULL OR next_at <= now() ORDER BY next_at NULLS FIRST LIMIT 200`)
	if err != nil {
		return err
	}
	var due []dueReminder
	for rows.Next() {
		var d dueReminder
		if err := rows.Scan(&d.chatID, &d.name, &d.content, &d.mt, &d.mid, &d.hours, &d.failures, &d.next); err != nil {
			rows.Close()
			return err
		}
		due = append(due, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, d := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		every := time.Duration(d.hours) * time.Hour
		if d.next == nil { // new, or imported: the first post comes one interval from now
			a.planReminder(ctx, d, now.Add(every), d.failures)
			continue
		}
		next := d.next.Add(every)
		for !next.After(now) { // the bot was off for a while: don't make up for every missed post
			next = next.Add(every)
		}
		if a.ModuleOff(ctx, d.chatID, "reminders") {
			a.planReminder(ctx, d, next, 0)
			continue
		}
		if a.postReminder(ctx, bot, d) {
			a.planReminder(ctx, d, next, 0)
			continue
		}
		if d.failures+1 >= ReminderGiveUpAfter {
			slog.Warn("A reminder could not be posted, so it is dropped", "chat", d.chatID, "name", d.name)
			_, _ = a.DB.Exec(ctx, `DELETE FROM reminders WHERE chat_id = $1 AND name = $2`, d.chatID, d.name)
			a.tellReminderDropped(ctx, bot, d)
			continue
		}
		a.planReminder(ctx, d, next, d.failures+1)
	}
	return nil
}

func (a *App) planReminder(ctx context.Context, d dueReminder, next time.Time, failures int) {
	if _, err := a.DB.Exec(ctx, `UPDATE reminders SET next_at = $3, failures = $4 WHERE chat_id = $1 AND name = $2`, d.chatID, d.name, next, failures); err != nil {
		slog.Error("Planning a reminder failed", "chat", d.chatID, "name", d.name, "err", err)
	}
}

func (a *App) postReminder(ctx context.Context, bot *gotgbot.Bot, d dueReminder) (sent bool) {
	defer func() {
		if p := recover(); p != nil {
			slog.Error("Posting a reminder panicked", "chat", d.chatID, "name", d.name, "panic", p)
			sent = false
		}
	}()
	c := &Ctx{App: a, Bot: bot, Ctx: ctx, L: a.UseChat(ctx, d.chatID)}
	chat := gotgbot.Chat{Id: d.chatID, Type: "supergroup"}
	if strings.Contains(d.content, "{chatname}") {
		var title string
		if found, _ := a.DB.Found(ctx, `SELECT title FROM chats WHERE chat_id = $1`, []any{d.chatID}, &title); found {
			chat.Title = title
		}
	}
	c.Msg = &gotgbot.Message{Chat: chat}
	user := &bot.User
	return c.SendSaved(user, d.content, d.mt, d.mid, SendOpts{Label: "reminder " + d.name, Chat: &chat, Alone: true}) != nil
}

// tellReminderDropped lets the admins know, through the chat's log chat when it has one.
func (a *App) tellReminderDropped(ctx context.Context, bot *gotgbot.Bot, d dueReminder) {
	logChat, err := a.LogChat(ctx, d.chatID)
	if err != nil || logChat == 0 {
		return
	}
	l := a.UseChat(ctx, d.chatID)
	a.SendTo(ctx, logChat, l.T("reminders.dropped", V{"name": d.name, "chat": d.chatID}), nil)
}

// RunReminderSweeper runs SweepReminders until ctx ends.
func (a *App) RunReminderSweeper(ctx context.Context, bot *gotgbot.Bot) {
	for {
		if err := a.SweepReminders(ctx, bot); err != nil && ctx.Err() == nil {
			slog.Error("Reminder sweep failed", "err", err)
		}
		if !pause(ctx, ReminderSweepEvery) {
			return
		}
	}
}
