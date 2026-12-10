package core

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	gotdlog "github.com/gotd/log"
	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
)

// MTProtoVersion names the MTProto library, its version and the API layer it speaks, e.g. "gotd/td v0.166.1 (layer 211)".
func MTProtoVersion() string {
	version := "unknown"
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == "github.com/gotd/td" {
				version = dep.Version
				if dep.Replace != nil && dep.Replace.Version != "" {
					version = dep.Replace.Version
				}
			}
		}
	}
	return fmt.Sprintf("gotd/td %s (layer %d)", version, tg.Layer)
}

// Full member lists through Telegram's MTProto interface (with gotd/td).
//
// The Bot API cannot list the members of a chat. MTProto can, for a bot that is an admin there, and that is what
// /zombies needs to find deleted accounts nobody has ever seen write. It is optional: without API_ID and API_HASH (from
// my.telegram.org) nothing here connects and ChatMembers says it has no list, and callers fall back to what the bot
// knows by itself.
//
// The client logs in with the bot token, only to read member lists; it receives no updates, so it never competes with
// the normal polling. Its session is kept in SessionFile (mount a volume there, or every start is a new login, which
// Telegram limits).

const (
	// SessionFile is where the MTProto session is kept. The first start logs in again.
	SessionFile      = "data/argo-mtproto.json"
	mtRetryAfter     = 5 * time.Minute // how long to wait before trying to connect again after a failure
	mtConnectTimeout = 60 * time.Second
	maxMembers       = 200_000
	participantsPage = 200
)

// ChatMember is somebody in a chat, as MTProto lists them.
type ChatMember struct {
	ID      int64
	Deleted bool
}

// MemberLister lists everyone in a chat. Replaceable in tests.
type MemberLister interface {
	Members(ctx context.Context, chatID int64) ([]ChatMember, error)
	Close() error
}

type mtState struct {
	connect  sync.Mutex // held while connecting, which can take a minute; mu is never held for that long
	mu       sync.Mutex
	lister   MemberLister
	failedAt time.Time
}

// MTProtoConfigured is true when API_ID and API_HASH are set (or a lister was given for tests).
func (a *App) MTProtoConfigured() bool {
	a.mt.mu.Lock()
	defer a.mt.mu.Unlock()
	return a.mt.lister != nil || (a.Cfg.APIID != 0 && a.Cfg.APIHash != "")
}

// SetMemberLister replaces the MTProto connection (for tests).
func (a *App) SetMemberLister(l MemberLister) {
	a.mt.mu.Lock()
	a.mt.lister = l
	a.mt.mu.Unlock()
}

func (a *App) memberLister() MemberLister {
	s := &a.mt
	ready := func() (MemberLister, bool) { // a lister, or whether to try connecting
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.lister != nil {
			return s.lister, false
		}
		try := a.Cfg.APIID != 0 && a.Cfg.APIHash != "" && (s.failedAt.IsZero() || time.Since(s.failedAt) >= mtRetryAfter)
		return nil, try
	}
	if l, try := ready(); l != nil || !try {
		return l
	}
	s.connect.Lock() // one connection attempt at a time
	defer s.connect.Unlock()
	if l, try := ready(); l != nil || !try {
		return l
	}
	c, err := connectMTProto(a.Cfg.APIID, a.Cfg.APIHash, a.Cfg.BotToken, dbHashes{a})
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.failedAt = time.Now()
		slog.Warn("MTProto client could not connect: "+err.Error(), "module", "core.mtproto")
		return nil
	}
	s.lister = c
	slog.Info("MTProto client connected", "module", "core.mtproto")
	return c
}

// StartMTProto connects in the background right at the start, so the first command that needs the member list
// doesn't wait for the connection (or for its timeout).
func (a *App) StartMTProto() {
	if a.Cfg.APIID == 0 || a.Cfg.APIHash == "" {
		return
	}
	go a.memberLister()
}

// ChatMembers is everyone in the chat, or ok = false when that can't be had (MTProto is off or failed).
func (a *App) ChatMembers(ctx context.Context, chatID int64) ([]ChatMember, bool) {
	l := a.memberLister()
	if l == nil {
		return nil, false
	}
	list, err := l.Members(ctx, chatID)
	if err != nil {
		slog.Warn("MTProto member list failed", "chat", chatID, "err", err)
		return nil, false
	}
	return list, true
}

// StopMTProto closes the connection, if there is one.
func (a *App) StopMTProto() {
	a.mt.mu.Lock()
	l := a.mt.lister
	a.mt.lister = nil
	a.mt.mu.Unlock()
	if l != nil {
		if err := l.Close(); err != nil {
			slog.Warn("Closing the MTProto client failed", "err", err)
		}
	}
}

// --- The connection ---------------------------------------------------------------------

// hashStore keeps the access hashes between restarts.
type hashStore interface {
	Load(channelID int64) (int64, bool)
	Save(channelID, hash int64)
}

type dbHashes struct{ a *App }

func (d dbHashes) Load(id int64) (int64, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var hash int64
	if err := d.a.DB.Pool.QueryRow(ctx, "SELECT access_hash FROM mtproto_hashes WHERE channel_id = $1", id).Scan(&hash); err != nil {
		return 0, false
	}
	return hash, true
}

func (d dbHashes) Save(id, hash int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := d.a.DB.Pool.Exec(ctx, `INSERT INTO mtproto_hashes (channel_id, access_hash) VALUES ($1, $2)
		ON CONFLICT (channel_id) DO UPDATE SET access_hash = EXCLUDED.access_hash`, id, hash); err != nil {
		slog.Warn("Could not save an MTProto access hash", "channel", id, "err", err, "module", "core.mtproto")
	}
}

type mtClient struct {
	store  hashStore // nil: the hashes are only kept in memory
	api    *tg.Client
	hashes sync.Map // channel id -> access hash, learned from the updates the bot receives
	users  sync.Map // user id -> access hash, the same for the accounts the bot has met (see mtusers.go)
	cancel context.CancelFunc
	done   chan struct{}
}

func connectMTProto(apiID int, apiHash, token string, store hashStore) (*mtClient, error) {
	if err := os.MkdirAll(filepath.Dir(SessionFile), 0o700); err != nil {
		return nil, err
	}
	// The library retries a failed session save over and over, which looks like a hang: say what is wrong right away.
	f, err := os.OpenFile(SessionFile, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("the session file can't be written (check the owner of the argo-data volume): %w", err)
	}
	_ = f.Close()
	mc := &mtClient{done: make(chan struct{}), store: store}
	// A bot can't name a supergroup to MTProto without its access hash (CHANNEL_INVALID), and the Bot API doesn't give
	// it out. Every update the bot receives carries the hash of its chat, so they are remembered here.
	opts := telegram.Options{
		SessionStorage: &session.FileStorage{Path: SessionFile},
		UpdateHandler:  telegram.UpdateHandlerFunc(func(_ context.Context, u tg.UpdatesClass) error { mc.learn(u); return nil }),
	}
	if os.Getenv("MTPROTO_DEBUG") != "" { // the library's own log, to find out why a connection hangs
		opts.Logger = gotdLog{}
	}
	client := telegram.NewClient(apiID, apiHash, opts)
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan error, 1)
	var stage atomic.Value // where the connection is, to say what hung when it times out
	stage.Store("connecting")
	mc.api, mc.cancel = client.API(), cancel
	go func() {
		defer close(mc.done)
		err := client.Run(ctx, func(ctx context.Context) error {
			stage.Store("checking the session")
			st, err := client.Auth().Status(ctx)
			if err == nil && !st.Authorized {
				stage.Store("logging in the bot")
				_, err = client.Auth().Bot(ctx, token)
			}
			ready <- err
			if err != nil {
				return err
			}
			<-ctx.Done()
			return nil
		})
		select {
		case ready <- err: // Run ended before it was ready
		default:
		}
	}()
	select {
	case err := <-ready:
		if err != nil {
			cancel()
			<-mc.done
			return nil, err
		}
		return mc, nil
	case <-time.After(mtConnectTimeout):
		cancel()
		return nil, fmt.Errorf("timed out while %v", stage.Load())
	}
}

// learn remembers the access hash of every channel in an update.
func (m *mtClient) learn(u tg.UpdatesClass) {
	var chats []tg.ChatClass
	var users []tg.UserClass
	switch v := u.(type) {
	case *tg.Updates:
		chats, users = v.Chats, v.Users
	case *tg.UpdatesCombined:
		chats, users = v.Chats, v.Users
	}
	for _, uc := range users {
		if usr, ok := uc.(*tg.User); ok && usr.AccessHash != 0 {
			m.users.Store(usr.ID, usr.AccessHash)
		}
	}
	for _, c := range chats {
		if ch, ok := c.(*tg.Channel); ok && ch.AccessHash != 0 {
			if old, had := m.hashes.Swap(ch.ID, ch.AccessHash); (!had || old.(int64) != ch.AccessHash) && m.store != nil {
				go m.store.Save(ch.ID, ch.AccessHash) // new, or changed: remember it for the next start
			}
		}
	}
}

func (m *mtClient) Members(ctx context.Context, chatID int64) ([]ChatMember, error) {
	var hash int64
	if chatID <= -1_000_000_000_000 {
		// The command that started this reached the MTProto connection too; give its update a moment to arrive.
		id := -chatID - 1_000_000_000_000
		if v, ok := m.hashes.Load(id); ok {
			hash = v.(int64)
		} else if m.store != nil {
			if h, ok := m.store.Load(id); ok {
				hash = h
				m.hashes.Store(id, h)
			}
		}
		for i := 0; i < 50 && hash == 0; i++ {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
			if v, ok := m.hashes.Load(id); ok {
				hash = v.(int64)
			}
		}
		if hash == 0 {
			slog.Warn("MTProto: no access hash for the chat yet", "chat", chatID, "module", "core.mtproto")
		}
	}
	return listMembers(ctx, m.api, chatID, maxMembers, hash)
}

func (m *mtClient) Close() error {
	m.cancel()
	select {
	case <-m.done:
	case <-time.After(5 * time.Second):
	}
	return nil
}

// mtAPI is the part of the MTProto API that listing members needs.
type mtAPI interface {
	ChannelsGetParticipants(ctx context.Context, request *tg.ChannelsGetParticipantsRequest) (tg.ChannelsChannelParticipantsClass, error)
	MessagesGetFullChat(ctx context.Context, chatID int64) (*tg.MessagesChatFull, error)
}

func usersOf(list []tg.UserClass, into map[int64]ChatMember, order *[]int64) {
	for _, uc := range list {
		u, ok := uc.(*tg.User)
		if !ok {
			continue
		}
		if _, dup := into[u.ID]; !dup {
			*order = append(*order, u.ID)
		}
		into[u.ID] = ChatMember{ID: u.ID, Deleted: u.Deleted}
	}
}

// listMembers is (id, deleted account) of everyone in the chat. A Bot API chat id -100... is a supergroup or channel
// (a bot may name a channel it belongs to without its access hash), other negative ids are basic groups.
func listMembers(ctx context.Context, api mtAPI, chatID int64, limit int, accessHash int64) ([]ChatMember, error) {
	found := map[int64]ChatMember{}
	var order []int64
	switch {
	case chatID <= -1_000_000_000_000:
		channel := &tg.InputChannel{ChannelID: -chatID - 1_000_000_000_000, AccessHash: accessHash}
		for offset := 0; offset < limit; {
			resp, err := api.ChannelsGetParticipants(ctx, &tg.ChannelsGetParticipantsRequest{
				Channel: channel, Filter: &tg.ChannelParticipantsRecent{}, Offset: offset, Limit: participantsPage,
			})
			if err != nil {
				return nil, err
			}
			page, ok := resp.(*tg.ChannelsChannelParticipants)
			if !ok || len(page.Participants) == 0 {
				break
			}
			usersOf(page.Users, found, &order)
			offset += len(page.Participants)
			if offset >= page.Count {
				break
			}
		}
	case chatID < 0:
		full, err := api.MessagesGetFullChat(ctx, -chatID)
		if err != nil {
			return nil, err
		}
		usersOf(full.Users, found, &order)
	default:
		return nil, fmt.Errorf("chat %d is not a group", chatID)
	}
	out := make([]ChatMember, 0, len(order))
	for _, id := range order {
		out = append(out, found[id])
	}
	return out, nil
}

// gotdLog passes the MTProto library's own log to slog (only with MTPROTO_DEBUG set).
type gotdLog struct{}

func (gotdLog) Enabled(context.Context, gotdlog.Level) bool { return true }

func (gotdLog) Log(_ context.Context, level gotdlog.Level, msg string, attrs ...gotdlog.Attr) {
	args := []any{"module", "mtproto.lib"}
	for _, a := range attrs {
		args = append(args, a.Key, a.Value.String())
	}
	slog.Log(context.Background(), slog.Level(level), "MTProto: "+msg, args...)
}
