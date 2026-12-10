package modules

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"argo/internal/core"
	"argo/internal/text"
)

// /adduser: for the owner and the developers. Asks Telegram through MTProto about an account and writes its name, id
// and username into the database, where @username lookups find it later. The answers are English only (an admin
// command must be understood by every staff member); only its line in /help is translated.

var (
	addUserIDRE   = regexp.MustCompile(`^-?\d{1,15}$`)
	addUserNameRE = regexp.MustCompile(`^@?([A-Za-z][A-Za-z0-9_]{3,31})$`)
)

func cmdAddUser(c *core.Ctx) error {
	var username string
	var id int64
	what := ""
	if word, _ := splitName(core.ArgsOf(c.Msg, c.Args)); word != "" {
		what = word
		switch {
		case addUserIDRE.MatchString(word):
			id, _ = strconv.ParseInt(word, 10, 64)
		case addUserNameRE.MatchString(word):
			username = addUserNameRE.FindStringSubmatch(word)[1]
		}
	} else if r := core.RepliedMessage(c.Msg); r != nil && r.From != nil {
		id, what = r.From.Id, strconv.FormatInt(r.From.Id, 10)
	}
	if what == "" {
		c.Say("Use <code>/adduser &lt;@username or id&gt;</code>, or reply to the user.")
		return nil
	}
	if id <= 0 && username == "" {
		c.Say(fmt.Sprintf("<code>%s</code> is neither an @username nor an id.", text.Esc(what)))
		return nil
	}
	u, err := c.App.LookupUser(c.Ctx, username, id)
	switch {
	case errors.Is(err, core.ErrNoMTProto):
		c.Say("MTProto is not available (API_ID and API_HASH are not set, or it could not connect), so I can't look anyone up.")
		return nil
	case errors.Is(err, core.ErrNotAUser):
		c.Say(fmt.Sprintf("<code>%s</code> is not a user: it belongs to a chat or a channel.", text.Esc(what)))
		return nil
	case errors.Is(err, core.ErrUserNotFound):
		c.Say(fmt.Sprintf("Telegram has no account <code>%s</code>, or I can't see it. I can only find an id of an account I have met; try the @username.", text.Esc(what)))
		return nil
	case err != nil:
		c.Say("Telegram refused the lookup: " + text.Esc(err.Error()))
		return nil
	}
	if u.Deleted {
		c.Say(fmt.Sprintf("The account <code>%d</code> is deleted, so I did not save it.", u.ID))
		return nil
	}
	added, err := c.App.StoreUser(c.Ctx, u)
	if err != nil {
		return err
	}
	head := "Updated in my database:"
	if added {
		head = "Saved in my database:"
	}
	name := text.Esc(u.Name())
	if name == "" {
		name = "no name"
	}
	uname := "no username"
	if u.Username != "" {
		uname = "@" + text.Esc(strings.TrimPrefix(u.Username, "@"))
	}
	c.Say(fmt.Sprintf("%s\n<b>Name:</b> %s\n<b>Username:</b> %s\n<b>ID:</b> <code>%d</code>", head, name, uname, u.ID))
	return nil
}
