package modules

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"argo/internal/core"
	"argo/internal/text"
)

// Reminders: a message (text, a file, a picture...) that the bot posts again every few hours. Admins set them up.

var (
	reminderNameRE  = regexp.MustCompile(`^[\p{L}\p{N}_.\-]{1,64}$`)
	reminderHoursRE = regexp.MustCompile(`^(\d{1,2})([hH]|[dD])?$`)
)

const maxReminderName = 64

func registerReminders(r *core.Router) {
	r.Command(cmdAddReminder, "addreminder")
	r.Command(cmdReminders, "reminders")
	r.Command(cmdRmReminder, "rmreminder")
	r.Command(cmdClearReminders, "clearreminders")
}

// parseReminderHours is the number of hours in "6", "6h" or "1d"; false when it is not between 1 and 24.
func parseReminderHours(word string) (int, bool) {
	m := reminderHoursRE.FindStringSubmatch(strings.TrimSpace(word))
	if m == nil {
		return 0, false
	}
	n, _ := strconv.Atoi(m[1])
	if strings.EqualFold(m[2], "d") {
		n *= 24
	}
	if n < core.MinReminderHours || n > core.MaxReminderHours {
		return 0, false
	}
	return n, true
}

func reminderGate(c *core.Ctx) bool {
	if !isGroup(c.Msg.Chat.Type) {
		c.Say(c.T("common.this_command_only_works_in_groups"))
		return false
	}
	return adminOnly(c)
}

func cmdAddReminder(c *core.Ctx) error {
	if !reminderGate(c) {
		return nil
	}
	nameWord, rest := splitName(core.ArgsOf(c.Msg, c.Args))
	hoursWord, body := splitName(rest)
	usage := c.T("reminders.use_addreminder", core.V{"MIN": core.MinReminderHours, "MAX": core.MaxReminderHours})
	if nameWord == "" || hoursWord == "" {
		c.Say(usage)
		return nil
	}
	name := strings.ToLower(strings.TrimLeft(nameWord, "#"))
	if !reminderNameRE.MatchString(name) {
		c.Say(c.T("reminders.a_name_is_a_single_word", core.V{"MAX_NAME": maxReminderName}))
		return nil
	}
	hours, ok := parseReminderHours(hoursWord)
	if !ok {
		c.Say(c.T("reminders.the_time_between_two_posts", core.V{"MIN": core.MinReminderHours, "MAX": core.MaxReminderHours}))
		return nil
	}
	replied := core.RepliedMessage(c.Msg)
	media := core.MediaOf(c.Msg)
	if media == nil {
		media = core.MediaOf(replied)
	}
	if body == "" && replied != nil {
		body = core.TextOf(replied)
	}
	if body == "" && media == nil {
		c.Say(c.T("reminders.tell_me_what_to_post", core.V{"usage": usage}))
		return nil
	}
	if err := c.Validate(body, media != nil); err != nil {
		return sayMarkupError(c, err)
	}

	chatID := c.Msg.Chat.Id
	exists, err := c.App.DB.Found(c.Ctx, `SELECT 1 FROM reminders WHERE chat_id = $1 AND name = $2`, []any{chatID, name}, new(int))
	if err != nil {
		return err
	}
	if !exists {
		var total int64
		if err := c.App.DB.Row(c.Ctx, `SELECT count(*) FROM reminders WHERE chat_id = $1`, []any{chatID}, &total); err != nil {
			return err
		}
		if total >= core.MaxReminders {
			c.Say(c.T("reminders.this_chat_already_has_reminders", core.V{"MAX": core.MaxReminders}))
			return nil
		}
	}
	var mt, mid any
	if media != nil {
		mt, mid = media.Kind, media.FileID
	}
	// next_at stays empty: the sweep starts the clock, so the first post comes one interval after this.
	if _, err := c.App.DB.Exec(c.Ctx, `INSERT INTO reminders (chat_id, name, content, media_type, media_file_id, every_hours, next_at, failures, created_by)
VALUES ($1, $2, $3, $4, $5, $6, NULL, 0, $7) ON CONFLICT (chat_id, name) DO UPDATE SET content = EXCLUDED.content,
media_type = EXCLUDED.media_type, media_file_id = EXCLUDED.media_file_id, every_hours = EXCLUDED.every_hours, next_at = NULL, failures = 0`,
		chatID, name, body, mt, mid, hours, c.User.Id); err != nil {
		return err
	}
	tag := "reminders.saved"
	if exists {
		tag = "reminders.updated"
	}
	c.Say(c.T(tag, core.V{"name": text.Esc(name), "every": text.DurationText(c.L, hours*3600)}))
	return nil
}

func cmdReminders(c *core.Ctx) error {
	if !reminderGate(c) {
		return nil
	}
	rows, err := c.App.DB.Pool.Query(c.Ctx, `SELECT name, every_hours, next_at FROM reminders WHERE chat_id = $1 ORDER BY name`, c.Msg.Chat.Id)
	if err != nil {
		return err
	}
	defer rows.Close()
	chatTitle := c.Msg.Chat.Title
	if chatTitle == "" {
		chatTitle = c.T("common.this_chat")
	}
	lines := []string{c.T("reminders.reminders_in", core.V{"v": text.Esc(chatTitle)}), ""}
	n := 0
	for rows.Next() {
		var name string
		var hours int
		var next *time.Time
		if err := rows.Scan(&name, &hours, &next); err != nil {
			return err
		}
		n++
		line := "• <code>" + text.Esc(name) + "</code>: " + c.T("reminders.every", core.V{"every": text.DurationText(c.L, hours*3600)})
		if next != nil {
			if left := time.Until(*next); left > time.Minute {
				line += c.T("reminders.next_in", core.V{"left": text.DurationText(c.L, int(left.Seconds()))})
			}
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if n == 0 {
		c.Say(c.T("reminders.there_are_none_yet", core.V{"title": lines[0]}))
		return nil
	}
	c.Say(strings.Join(lines, "\n"))
	return nil
}

func cmdRmReminder(c *core.Ctx) error {
	if !reminderGate(c) {
		return nil
	}
	word, _ := splitName(c.Args)
	if word == "" {
		c.Say(c.T("reminders.use_rmreminder"))
		return nil
	}
	name := strings.ToLower(strings.TrimLeft(word, "#"))
	removed, err := c.App.DB.Exec(c.Ctx, `DELETE FROM reminders WHERE chat_id = $1 AND name = $2`, c.Msg.Chat.Id, name)
	if err != nil {
		return err
	}
	if removed > 0 {
		c.Say(c.T("reminders.removed", core.V{"name": text.Esc(name)}))
	} else {
		c.Say(c.T("reminders.there_is_no_reminder_called", core.V{"name": text.Esc(name)}))
	}
	return nil
}

func cmdClearReminders(c *core.Ctx) error {
	if !reminderGate(c) {
		return nil
	}
	removed, err := c.App.DB.Exec(c.Ctx, `DELETE FROM reminders WHERE chat_id = $1`, c.Msg.Chat.Id)
	if err != nil {
		return err
	}
	if removed == 0 {
		c.Say(c.T("reminders.there_are_no_reminders_in_this"))
		return nil
	}
	c.Say(c.T("reminders.done_reminders_removed", core.V{"removed": removed}))
	return nil
}
