package core

import (
	"sync"
	"time"
)

// Telling a join or a leave that arrived as a service message from one that did not.
//
// Telegram announces who joined or left with a service message in the chat ("X joined the group"), and, to bots that
// are admins, with a chat_member update as well. In a group whose member list is hidden, or in a big one, the
// service messages are not sent at all, so only the update tells the bot. The greetings module handles both: the
// service message at once, and the update after a short wait, only when no service message came for the same person.

// MemberWait is how long an update waits for the service message of the same event.
var MemberWait = 3 * time.Second

const (
	memberWindow = 4 * time.Second // a service message this long before the update still counts as the same event
	memberMax    = 5000
)

type memberKey struct {
	kind         string
	chat, userID int64
}

type memberMarks struct {
	mu sync.Mutex
	m  map[memberKey]time.Time
}

// MarkMember records that a service message about the user ("join" or "leave") was handled.
func (a *App) MarkMember(kind string, chatID, userID int64) {
	a.marks.mu.Lock()
	defer a.marks.mu.Unlock()
	if a.marks.m == nil || len(a.marks.m) > memberMax {
		a.marks.m = map[memberKey]time.Time{}
	}
	a.marks.m[memberKey{kind, chatID, userID}] = time.Now()
}

// NoServiceMessage is for a chat_member update: it waits a moment and says whether the service message of the same
// event never came, so that the update has to do the greeting itself.
func (a *App) NoServiceMessage(kind string, chatID, userID int64) bool {
	arrived := time.Now()
	if MemberWait > 0 {
		time.Sleep(MemberWait)
	}
	a.marks.mu.Lock()
	defer a.marks.mu.Unlock()
	return !a.marks.m[memberKey{kind, chatID, userID}].After(arrived.Add(-memberWindow))
}

// joinBlockedFor is how long a newcomer the join blacklist has banned stays marked, for the greetings and the captcha.
const joinBlockedFor = 30 * time.Second

// TryBlockJoin records that the join blacklist deals with this newcomer, and says whether this is the first time:
// the service message and the chat_member update of the same join both reach the blacklist, and only one of them
// may ban the person and say why.
func (a *App) TryBlockJoin(chatID, userID int64) bool {
	a.marks.mu.Lock()
	defer a.marks.mu.Unlock()
	if a.marks.m == nil || len(a.marks.m) > memberMax {
		a.marks.m = map[memberKey]time.Time{}
	}
	key := memberKey{"blocked", chatID, userID}
	if at, ok := a.marks.m[key]; ok && time.Since(at) < joinBlockedFor {
		return false
	}
	a.marks.m[key] = time.Now()
	return true
}

// UndoBlockJoin forgets the mark of a ban that did not happen.
func (a *App) UndoBlockJoin(chatID, userID int64) {
	a.marks.mu.Lock()
	defer a.marks.mu.Unlock()
	delete(a.marks.m, memberKey{"blocked", chatID, userID})
}

// JoinBlocked tells whether the join blacklist has just banned this newcomer (there is nobody to greet or test).
func (a *App) JoinBlocked(chatID, userID int64) bool {
	a.marks.mu.Lock()
	defer a.marks.mu.Unlock()
	at, ok := a.marks.m[memberKey{"blocked", chatID, userID}]
	return ok && time.Since(at) < joinBlockedFor
}

// quietLeaveFor is how long the "X removed Y" service message of a silent ban is expected after the ban.
const quietLeaveFor = 30 * time.Second

// QuietLeave records that a silent ban is removing this person: the service message that says so is deleted.
func (a *App) QuietLeave(chatID, userID int64) {
	a.marks.mu.Lock()
	defer a.marks.mu.Unlock()
	if a.marks.m == nil || len(a.marks.m) > memberMax {
		a.marks.m = map[memberKey]time.Time{}
	}
	a.marks.m[memberKey{"quietleave", chatID, userID}] = time.Now()
}

// UndoQuietLeave forgets the mark of a ban that did not happen.
func (a *App) UndoQuietLeave(chatID, userID int64) {
	a.marks.mu.Lock()
	defer a.marks.mu.Unlock()
	delete(a.marks.m, memberKey{"quietleave", chatID, userID})
}

// TakeQuietLeave says whether a silent ban just removed this person (once: the mark is used up).
func (a *App) TakeQuietLeave(chatID, userID int64) bool {
	a.marks.mu.Lock()
	defer a.marks.mu.Unlock()
	key := memberKey{"quietleave", chatID, userID}
	at, ok := a.marks.m[key]
	if ok {
		delete(a.marks.m, key)
	}
	return ok && time.Since(at) < quietLeaveFor
}
