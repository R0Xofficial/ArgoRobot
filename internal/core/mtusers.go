package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/tg"
)

// Looking a user up through MTProto (for /adduser). A bot may resolve any @username, but an account can only be named
// by id when its access hash is known, and the hash is only handed out for accounts the bot has met: the updates the
// bot receives carry them, and they are remembered here for as long as the bot runs.

var (
	// ErrNoMTProto: API_ID / API_HASH are not set, or the connection failed.
	ErrNoMTProto = errors.New("MTProto is not available")
	// ErrUserNotFound: Telegram has no such account, or it can't be seen by this bot.
	ErrUserNotFound = errors.New("user not found")
	// ErrNotAUser: the @username belongs to a chat or a channel.
	ErrNotAUser = errors.New("not a user")
)

// MTUser is an account as MTProto describes it.
type MTUser struct {
	ID        int64
	FirstName string
	LastName  string
	Username  string
	Bot       bool
	Deleted   bool
}

// Name is first and last name.
func (u *MTUser) Name() string { return strings.TrimSpace(u.FirstName + " " + u.LastName) }

// UserLooker finds accounts. The MTProto connection is one; tests bring their own.
type UserLooker interface {
	// LookupUser finds an account by @username (without the @) or, when the username is empty, by id.
	LookupUser(ctx context.Context, username string, id int64) (*MTUser, error)
}

// LookupUser asks Telegram through MTProto about a user.
func (a *App) LookupUser(ctx context.Context, username string, id int64) (*MTUser, error) {
	l, _ := a.memberLister().(UserLooker)
	if l == nil {
		return nil, ErrNoMTProto
	}
	return l.LookupUser(ctx, username, id)
}

// StoreUser writes a user into the phone book (the users table) whatever the cache says, and reports whether the
// user was new there.
func (a *App) StoreUser(ctx context.Context, u *MTUser) (added bool, err error) {
	old, err := a.UserByID(ctx, u.ID)
	if err != nil {
		return false, err
	}
	name := u.Name()
	if _, err := a.DB.Exec(ctx, upsertUser, u.ID, nullable(name), nullable(u.Username), u.Bot, nullable(u.FirstName), nullable(u.LastName)); err != nil {
		return false, err
	}
	a.users.put(u.ID, seenUser{name, u.Username, time.Now()})
	return old == nil, nil
}

// mtUserAPI is the part of the MTProto API that finding a user needs.
type mtUserAPI interface {
	ContactsResolveUsername(ctx context.Context, request *tg.ContactsResolveUsernameRequest) (*tg.ContactsResolvedPeer, error)
	UsersGetUsers(ctx context.Context, id []tg.InputUserClass) ([]tg.UserClass, error)
}

func mtUserOf(u *tg.User) *MTUser {
	name := u.Username
	if name == "" && len(u.Usernames) > 0 { // a user with several usernames: take the active one
		for _, n := range u.Usernames {
			if n.Active {
				name = n.Username
				break
			}
		}
	}
	return &MTUser{ID: u.ID, FirstName: u.FirstName, LastName: u.LastName, Username: name, Bot: u.Bot, Deleted: u.Deleted}
}

// lookupUser is LookupUser over an API; hashes holds the access hashes of the accounts the bot has met.
func lookupUser(ctx context.Context, api mtUserAPI, hashes *sync.Map, username string, id int64) (*MTUser, error) {
	remember := func(u *tg.User) {
		if u.AccessHash != 0 {
			hashes.Store(u.ID, u.AccessHash)
		}
	}
	if username != "" {
		res, err := api.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: strings.TrimPrefix(username, "@")})
		if err != nil {
			if strings.Contains(err.Error(), "USERNAME_NOT_OCCUPIED") || strings.Contains(err.Error(), "USERNAME_INVALID") {
				return nil, ErrUserNotFound
			}
			return nil, err
		}
		peer, ok := res.Peer.(*tg.PeerUser)
		if !ok {
			return nil, ErrNotAUser
		}
		for _, uc := range res.Users {
			if u, ok := uc.(*tg.User); ok && u.ID == peer.UserID {
				remember(u)
				return mtUserOf(u), nil
			}
		}
		return nil, ErrUserNotFound
	}
	var hash int64
	if v, ok := hashes.Load(id); ok {
		hash = v.(int64)
	}
	users, err := api.UsersGetUsers(ctx, []tg.InputUserClass{&tg.InputUser{UserID: id, AccessHash: hash}})
	if err != nil {
		if strings.Contains(err.Error(), "USER_ID_INVALID") || strings.Contains(err.Error(), "PEER_ID_INVALID") {
			return nil, ErrUserNotFound
		}
		return nil, err
	}
	for _, uc := range users {
		if u, ok := uc.(*tg.User); ok && u.ID == id {
			remember(u)
			return mtUserOf(u), nil
		}
	}
	return nil, fmt.Errorf("%w: %d", ErrUserNotFound, id)
}

// LookupUser is UserLooker for the MTProto connection.
func (m *mtClient) LookupUser(ctx context.Context, username string, id int64) (*MTUser, error) {
	return lookupUser(ctx, m.api, &m.users, username, id)
}
