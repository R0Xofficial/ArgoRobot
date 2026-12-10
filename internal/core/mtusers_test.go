package core

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/gotd/td/tg"
)

type fakeUserAPI struct {
	byName  map[string]*tg.ContactsResolvedPeer
	byID    map[int64]*tg.User
	gotHash int64
}

func (f *fakeUserAPI) ContactsResolveUsername(_ context.Context, r *tg.ContactsResolveUsernameRequest) (*tg.ContactsResolvedPeer, error) {
	if p, ok := f.byName[r.Username]; ok {
		return p, nil
	}
	return nil, errors.New("rpc error code 400: USERNAME_NOT_OCCUPIED")
}

func (f *fakeUserAPI) UsersGetUsers(_ context.Context, id []tg.InputUserClass) ([]tg.UserClass, error) {
	in := id[0].(*tg.InputUser)
	f.gotHash = in.AccessHash
	if u, ok := f.byID[in.UserID]; ok && (in.AccessHash == u.AccessHash) {
		return []tg.UserClass{u}, nil
	}
	return nil, errors.New("rpc error code 400: USER_ID_INVALID")
}

func TestLookupUser(t *testing.T) {
	ann := &tg.User{ID: 77, FirstName: "Ann", LastName: "Lee", Username: "annlee", AccessHash: 555}
	api := &fakeUserAPI{
		byName: map[string]*tg.ContactsResolvedPeer{
			"annlee":   {Peer: &tg.PeerUser{UserID: 77}, Users: []tg.UserClass{ann}},
			"somechat": {Peer: &tg.PeerChannel{ChannelID: 5}},
		},
		byID: map[int64]*tg.User{77: ann},
	}
	var hashes sync.Map
	ctx := context.Background()

	if _, err := lookupUser(ctx, api, &hashes, "", 77); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("an id without a known hash should not be found: %v", err)
	}
	u, err := lookupUser(ctx, api, &hashes, "annlee", 0)
	if err != nil || u.ID != 77 || u.Name() != "Ann Lee" || u.Username != "annlee" || u.Bot {
		t.Fatalf("by username: %+v %v", u, err)
	}
	// The hash seen on the way makes the id work.
	if u, err = lookupUser(ctx, api, &hashes, "", 77); err != nil || u.ID != 77 || api.gotHash != 555 {
		t.Fatalf("by id: %+v %v hash %d", u, err, api.gotHash)
	}
	if _, err = lookupUser(ctx, api, &hashes, "nobody_here", 0); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("unknown username: %v", err)
	}
	if _, err = lookupUser(ctx, api, &hashes, "somechat", 0); !errors.Is(err, ErrNotAUser) {
		t.Fatalf("a channel: %v", err)
	}
}

func TestLearnUserHash(t *testing.T) {
	m := &mtClient{}
	m.learn(&tg.Updates{Users: []tg.UserClass{&tg.User{ID: 9, AccessHash: 42}, &tg.UserEmpty{ID: 10}}})
	if v, ok := m.users.Load(int64(9)); !ok || v.(int64) != 42 {
		t.Fatalf("hash not learned: %v %v", v, ok)
	}
}
