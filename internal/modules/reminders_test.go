package modules_test

import (
	"strings"
	"testing"
	"time"

	. "argo/internal/testutil"
)

func has(t *testing.T, e *Env, sub string) {
	t.Helper()
	if got := lastText(t, e); !strings.Contains(got, sub) {
		t.Errorf("got %q, want it to contain %q", got, sub)
	}
}

func TestRemindersSetListRemove(t *testing.T) {
	e := setup(t)
	e.Send(Msg{Chat: chat, From: carol, Text: "/addreminder kind 6 Be kind"})
	has(t, e, "Only chat admins can use this command.")

	e.Send(Msg{Chat: chat, From: alice, Text: "/addreminder"})
	has(t, e, "/addreminder")
	for _, bad := range []string{"/addreminder kind 0 hi", "/addreminder kind 25 hi", "/addreminder kind x hi", "/addreminder kind 2d hi"} {
		e.Send(Msg{Chat: chat, From: alice, Text: bad})
		has(t, e, "whole number of hours")
	}
	e.Send(Msg{Chat: chat, From: alice, Text: "/addreminder bad!name 6 hi"})
	has(t, e, "single word")
	e.Send(Msg{Chat: chat, From: alice, Text: "/addreminder kind 6"})
	has(t, e, "Tell me what to post")

	e.Send(Msg{Chat: chat, From: alice, Text: "/addreminder #Kind 6 Be kind"})
	has(t, e, "Saved the reminder")
	e.Send(Msg{Chat: chat, From: alice, Text: "/addreminder kind 1d Be kinder"})
	has(t, e, "Updated the reminder")

	e.Send(Msg{Chat: chat, From: alice, Text: "/reminders"})
	has(t, e, "<code>kind</code>")
	e.Send(Msg{Chat: chat, From: alice, Text: "/rmreminder nope"})
	has(t, e, "no reminder called")
	e.Send(Msg{Chat: chat, From: alice, Text: "/rmreminder KIND"})
	has(t, e, "Removed the reminder")
	e.Send(Msg{Chat: chat, From: alice, Text: "/reminders"})
	has(t, e, "none yet")
}

func TestRemindersLimitAndClear(t *testing.T) {
	e := setup(t)
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		e.Send(Msg{Chat: chat, From: alice, Text: "/addreminder " + n + " 3 text"})
		has(t, e, "Saved the reminder")
	}
	e.Send(Msg{Chat: chat, From: alice, Text: "/addreminder f 3 text"})
	has(t, e, "already has 5 reminders")
	// replacing one of the five is still fine
	e.Send(Msg{Chat: chat, From: alice, Text: "/addreminder a 4 other"})
	has(t, e, "Updated the reminder")
	e.Send(Msg{Chat: chat, From: alice, Text: "/clearreminders"})
	has(t, e, "5</b> reminders removed")
	e.Send(Msg{Chat: chat, From: alice, Text: "/clearreminders"})
	has(t, e, "no reminders")
}

func TestRemindersSweep(t *testing.T) {
	e := setup2(t)
	e.Send(Msg{Chat: chat, From: alice, Text: "/addreminder kind 2 Be kind"})
	sent := func() int { return len(e.Fake.Calls("sendMessage")) }
	sweep := func() {
		t.Helper()
		if err := e.App.SweepReminders(e.Ctx(), e.Bot); err != nil {
			t.Fatal(err)
		}
	}
	n := sent()
	sweep() // the first sweep only starts the clock
	if sent() != n {
		t.Fatal("posted before the first interval")
	}
	var next time.Time
	if err := e.App.DB.Row(e.Ctx(), `SELECT next_at FROM reminders WHERE chat_id = $1`, []any{chat}, &next); err != nil || time.Until(next) < 119*time.Minute {
		t.Fatalf("next_at %v %v", next, err)
	}
	sweep()
	if sent() != n {
		t.Fatal("posted too early")
	}

	// Due now, and the bot was off for five hours: one post, next one on the grid.
	if _, err := e.App.DB.Exec(e.Ctx(), `UPDATE reminders SET next_at = now() - interval '5 hours'`); err != nil {
		t.Fatal(err)
	}
	sweep()
	if sent() != n+1 {
		t.Fatalf("posts: %d", sent()-n)
	}
	if !strings.Contains(lastText(t, e), "Be kind") {
		t.Errorf("got %q", lastText(t, e))
	}
	if err := e.App.DB.Row(e.Ctx(), `SELECT next_at FROM reminders WHERE chat_id = $1`, []any{chat}, &next); err != nil || !next.After(time.Now()) {
		t.Fatalf("next_at %v %v", next, err)
	}
	sweep()
	if sent() != n+1 {
		t.Fatal("posted twice for one interval")
	}

	// A module switched off posts nothing but keeps the reminder.
	if _, err := e.App.DB.Exec(e.Ctx(), `UPDATE reminders SET next_at = now() - interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	e.Send(Msg{Chat: chat, From: owner, Text: "/disablemodule reminders"})
	n = sent()
	sweep()
	if sent() != n {
		t.Error("posted while the module is off")
	}
	var left int
	if err := e.App.DB.Row(e.Ctx(), `SELECT count(*) FROM reminders`, nil, &left); err != nil || left != 1 {
		t.Errorf("reminders left: %d %v", left, err)
	}
}

func TestRemindersGiveUp(t *testing.T) {
	e := setup(t)
	e.Send(Msg{Chat: chat, From: alice, Text: "/addreminder kind 1 Be kind"})
	for i := 0; i < 5; i++ {
		e.Fake.Fail("sendMessage", 403, "Forbidden: bot was kicked from the supergroup chat")
		if _, err := e.App.DB.Exec(e.Ctx(), `UPDATE reminders SET next_at = now() - interval '1 minute'`); err != nil {
			t.Fatal(err)
		}
		if err := e.App.SweepReminders(e.Ctx(), e.Bot); err != nil {
			t.Fatal(err)
		}
	}
	var left int
	if err := e.App.DB.Row(e.Ctx(), `SELECT count(*) FROM reminders`, nil, &left); err != nil || left != 0 {
		t.Errorf("reminders left after repeated failures: %d %v", left, err)
	}
}

func TestRemindersBackup(t *testing.T) {
	e := setup2(t)
	e.Send(Msg{Chat: chat, From: alice, Text: "/addreminder kind 6 Be kind"})
	e.Fake.Reset()
	e.Send(Msg{Chat: chat, From: owner, Text: "/export reminders"})
	docs := e.Fake.Calls("sendDocument")
	if len(docs) != 1 || !strings.Contains(docs[0].P["_file_document"], `"reminders"`) {
		t.Fatalf("documents: %+v", docs)
	}
	data := docs[0].P["_file_document"]
	if _, err := e.App.DB.Exec(e.Ctx(), `DELETE FROM reminders WHERE chat_id = $1`, chat); err != nil {
		t.Fatal(err)
	}
	e.Fake.SetFile("r1", []byte(data))
	e.Send(documentMsg(owner, "/import reminders", "r1"))
	contains(t, lastText(t, e), "1 added")
	var hours int
	var content string
	if err := e.App.DB.Row(e.Ctx(), `SELECT every_hours, content FROM reminders WHERE chat_id = $1 AND name = 'kind'`, []any{chat}, &hours, &content); err != nil || hours != 6 || content != "Be kind" {
		t.Fatalf("restored: %d %q %v", hours, content, err)
	}

	// Hours outside 1..24, a bad name and more than five rows are skipped.
	rows := `{"argo_backup":1,"items":{"reminders":[{"name":"a","content":"x","every_hours":0},{"name":"b","content":"x","every_hours":25},{"name":"bad name!","content":"x","every_hours":3},` +
		`{"name":"c1","content":"x","every_hours":3},{"name":"c2","content":"x","every_hours":3},{"name":"c3","content":"x","every_hours":3},{"name":"c4","content":"x","every_hours":3},{"name":"c5","content":"x","every_hours":3},{"name":"c6","content":"x","every_hours":3}]}}`
	e.Fake.SetFile("r2", []byte(rows))
	if _, err := e.App.DB.Exec(e.Ctx(), `DELETE FROM reminders WHERE chat_id = $1`, chat); err != nil {
		t.Fatal(err)
	}
	e.Send(documentMsg(owner, "/import reminders", "r2"))
	var total int
	if err := e.App.DB.Row(e.Ctx(), `SELECT count(*) FROM reminders WHERE chat_id = $1`, []any{chat}, &total); err != nil || total > 5 || total == 0 {
		t.Fatalf("rows after import: %d %v", total, err)
	}
	if ok, _ := e.App.DB.Found(e.Ctx(), `SELECT 1 FROM reminders WHERE chat_id = $1 AND name IN ('a', 'b', 'bad name!')`, []any{chat}, new(int)); ok {
		t.Error("an invalid row was imported")
	}
}
