package modules_test

import (
	"context"
	"testing"

	"argo/internal/core"
	. "argo/internal/testutil"
)

type fakeLooker struct {
	fakeLister
	users map[string]*core.MTUser // by "@name" or by "#id"
}

func (f fakeLooker) LookupUser(_ context.Context, username string, id int64) (*core.MTUser, error) {
	key := "@" + username
	if username == "" {
		key = "#" + string(rune('0'+id%10)) // ids in these tests end in a distinct digit
	}
	if u, ok := f.users[key]; ok {
		return u, nil
	}
	if username == "channelname" {
		return nil, core.ErrNotAUser
	}
	return nil, core.ErrUserNotFound
}

func TestAddUser(t *testing.T) {
	e := setup2(t)
	e.App.SetMemberLister(fakeLooker{users: map[string]*core.MTUser{
		"@annlee":  {ID: 7771, FirstName: "Ann", LastName: "Lee", Username: "annlee"},
		"#2":       {ID: 7772, FirstName: "Bez Username"},
		"@gone":    {ID: 7773, Deleted: true},
		"@botty_b": {ID: 7774, FirstName: "Botty", Username: "botty_b", Bot: true},
	}})

	// Not for chat admins or the bot's lower staff.
	for _, p := range []Person{alice, sudo} {
		e.Send(Msg{Chat: chat, From: p, Text: "/adduser @annlee"})
		if found, _ := e.App.DB.Found(e.Ctx(), `SELECT 1 FROM users WHERE user_id = 7771`, nil, new(int)); found {
			t.Fatalf("%s could add a user", p.Name)
		}
	}

	e.Send(Msg{Chat: chat, From: root, Text: "/adduser"})
	has(t, e, "/adduser")
	e.Send(Msg{Chat: chat, From: root, Text: "/adduser what?"})
	has(t, e, "neither")

	e.Send(Msg{Chat: chat, From: root, Text: "/adduser @annlee"})
	has(t, e, "Saved in my database")
	var name, username string
	if err := e.App.DB.Row(e.Ctx(), `SELECT name, username FROM users WHERE user_id = 7771`, nil, &name, &username); err != nil || name != "Ann Lee" || username != "annlee" {
		t.Fatalf("stored: %q %q %v", name, username, err)
	}

	e.Send(Msg{Chat: chat, From: root, Text: "/adduser 7772"})
	has(t, e, "Saved in my database")
	has(t, e, "no username")
	e.Send(Msg{Chat: chat, From: root, Text: "/adduser 7772"})
	has(t, e, "Updated in my database")

	e.Send(Msg{Chat: chat, From: root, Text: "/adduser @gone"})
	has(t, e, "is deleted")
	if found, _ := e.App.DB.Found(e.Ctx(), `SELECT 1 FROM users WHERE user_id = 7773`, nil, new(int)); found {
		t.Error("a deleted account was saved")
	}
	e.Send(Msg{Chat: chat, From: root, Text: "/adduser @botty_b"})
	var isBot bool
	if err := e.App.DB.Row(e.Ctx(), `SELECT is_bot FROM users WHERE user_id = 7774`, nil, &isBot); err != nil || !isBot {
		t.Errorf("bot flag: %v %v", isBot, err)
	}
	e.Send(Msg{Chat: chat, From: root, Text: "/adduser @channelname"})
	has(t, e, "not a user")
	e.Send(Msg{Chat: chat, From: root, Text: "/adduser @unknown_x"})
	has(t, e, "Telegram has no account")

	// A reply names the user by id.
	e.Send(Msg{Chat: chat, From: root, Text: "/adduser", Reply: &Msg{Chat: chat, From: Person{ID: 7772, Name: "Bez Username"}, Text: "hi"}})
	has(t, e, "Updated in my database")
}

func TestAddUserWithoutMTProto(t *testing.T) {
	e := setup2(t)
	e.Send(Msg{Chat: chat, From: root, Text: "/adduser @annlee"})
	has(t, e, "MTProto is not available")
}
