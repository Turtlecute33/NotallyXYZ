package core

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const invite = "desktop-test-invite-0123456789"

// testServer builds and runs the real server of ../../server on a free loopback port.
func testServer(t *testing.T) *url.URL {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "server")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = "../../server"
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build server: %v\n%s", err, out)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "DATA_DIR="+t.TempDir(), "LISTEN_ADDR="+addr, "SIGNUP_TOKEN="+invite)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	u, _ := url.Parse("http://" + addr)
	for range 100 {
		if resp, err := http.Get(u.String() + "/v1/health"); err == nil {
			resp.Body.Close()
			return u
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("server did not start")
	return nil
}

type device struct {
	store  *NoteStore
	engine *Engine
}

func newDevice(t *testing.T, server *url.URL, keys Keys) *device {
	t.Helper()
	store, err := OpenNoteStore(t.TempDir(), keys)
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(store, NewAPI(server, keys))
	t.Cleanup(func() { engine.Stop(); store.Close() })
	return &device{store, engine}
}

func (d *device) sync(t *testing.T) {
	t.Helper()
	d.engine.Sync()
	if st := d.engine.Status(); st.Error != "" {
		t.Fatalf("sync: %s", st.Error)
	}
}

func account(t *testing.T) (*url.URL, Keys) {
	server := testServer(t)
	keys := GenerateKeys()
	if created, err := NewAPI(server, keys).CreateAccount(context.Background(), invite); err != nil || !created {
		t.Fatalf("create account: %v", err)
	}
	return server, keys
}

func TestSyncNotesLabelsBlobsAndConflicts(t *testing.T) {
	server, keys := account(t)
	a, b := newDevice(t, server, keys), newDevice(t, server, keys)

	file := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.WriteFile(file, bytes.Repeat([]byte{7}, 100_000), 0o600); err != nil {
		t.Fatal(err)
	}
	att, err := a.store.ImportAttachment(file, "image/jpeg")
	if err != nil {
		t.Fatal(err)
	}
	note := NewNote(TypeNote)
	note.Title, note.Body, note.Labels, note.Images = "Plan", "base", []string{"Work"}, []FileAttachment{att}
	if err := a.store.Save(note); err != nil {
		t.Fatal(err)
	}
	a.sync(t)
	b.sync(t)
	got, ok := b.store.Note(note.ID)
	if !ok || got.Body != "base" || len(b.store.Labels()) != 1 {
		t.Fatalf("B did not get the note and label: %+v", got)
	}
	if data, err := b.store.AttachmentData(att.LocalName); err != nil || len(data) != 100_000 {
		t.Fatalf("attachment: %v", err)
	}

	// Both edit the content: B keeps its version and gets a conflict copy.
	na, nb := got, got
	na.Body, na.Pinned = "from A", true
	nb.Body = "from B"
	_ = a.store.Save(na)
	_ = b.store.Save(nb)
	a.sync(t)
	b.sync(t)
	a.sync(t)
	for _, d := range []*device{a, b} {
		n, _ := d.store.Note(note.ID)
		if n.Body != "from B" || !n.Pinned || len(d.store.Notes()) != 2 {
			t.Fatalf("after conflict: %+v (%d notes)", n, len(d.store.Notes()))
		}
	}

	// Label rename on B reaches A, in the notes too.
	_ = b.store.RenameLabel("Work", "Job")
	b.sync(t)
	a.sync(t)
	n, _ := a.store.Note(note.ID)
	if labels := a.store.Labels(); len(labels) != 1 || labels[0].Value != "Job" || n.Labels[0] != "Job" {
		t.Fatalf("rename: %+v %+v", labels, n.Labels)
	}

	// Deletion reaches the other device.
	_ = a.store.DeleteForever(note.ID)
	a.sync(t)
	b.sync(t)
	if _, ok := b.store.Note(note.ID); ok {
		t.Fatal("deletion did not reach B")
	}
	a.sync(t)
	if _, ok := a.store.Note(note.ID); ok {
		t.Fatal("deleted note came back on A")
	}
}

func TestForgedDeletionsAreRepaired(t *testing.T) {
	server, keys := account(t)
	a := newDevice(t, server, keys)
	note := NewNote(TypeNote)
	note.Title, note.Labels = "Keep me", []string{"Work"}
	_ = a.store.Save(note)
	a.sync(t)

	// Someone with the bearer token writes deletions that do not open.
	ctx := context.Background()
	api := NewAPI(server, keys)
	page, err := api.Changes(ctx, 0, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	var forged []OutgoingChange
	for _, ch := range page.Changes {
		forged = append(forged, OutgoingChange{Kind: ch.Kind, ID: ch.ID, Base: ch.Seq, Data: bytes.Repeat([]byte{1}, 400)})
	}
	if res, err := api.Push(ctx, forged); err != nil || len(res) != 2 || res[0].Conflict {
		t.Fatalf("forge: %v %+v", err, res)
	}
	a.sync(t)
	if n, ok := a.store.Note(note.ID); !ok || n.Title != "Keep me" || len(a.store.Labels()) != 1 {
		t.Fatal("forged deletion was applied")
	}
	// A pushed both records again: a new device gets them.
	c := newDevice(t, server, keys)
	c.sync(t)
	if n, ok := c.store.Note(note.ID); !ok || n.Title != "Keep me" || len(c.store.Labels()) != 1 {
		t.Fatal("server copy was not repaired")
	}

	// A change without data, or with a sealed note, is no deletion either.
	before := len(a.store.Notes())
	err = a.store.ApplyRemote([]RemoteChange{
		{Kind: "note", ID: note.ID, Seq: 1000},
		{Kind: "note", ID: note.ID, Seq: 1001, Data: keys.Seal("note", note.ID, EncodeNote(note))},
	}, 0)
	if err != nil || len(a.store.Notes()) != before {
		t.Fatalf("deletion without tombstone applied: %v", err)
	}
	// An authentic tombstone deletes.
	err = a.store.ApplyRemote([]RemoteChange{
		{Kind: "note", ID: note.ID, Seq: 1002, Data: keys.Seal("note", note.ID, tombstone)},
	}, 0)
	if _, ok := a.store.Note(note.ID); err != nil || ok {
		t.Fatal("authentic tombstone not applied")
	}
}

func TestOpenEditorDefersRemoteChange(t *testing.T) {
	server, keys := account(t)
	a, b := newDevice(t, server, keys), newDevice(t, server, keys)
	note := NewNote(TypeNote)
	note.Title = "Draft"
	_ = a.store.Save(note)
	a.sync(t)
	b.sync(t)

	b.store.EditorOpened(note.ID)
	edited := note
	edited.Body = "remote edit"
	_ = a.store.Save(edited)
	a.sync(t)
	b.sync(t)
	if n, _ := b.store.Note(note.ID); n.Body != "" {
		t.Fatal("remote change replaced the open note")
	}
	local, _ := b.store.Note(note.ID)
	local.Color = "#FAAFA9"
	_ = b.store.Save(local)
	b.sync(t) // held back: no push before the merge
	b.store.EditorClosed(note.ID)
	b.sync(t)
	a.sync(t)
	for _, d := range []*device{a, b} {
		if n, _ := d.store.Note(note.ID); n.Body != "remote edit" || n.Color != "#FAAFA9" {
			t.Fatalf("merge after close: %+v", n)
		}
	}
}

// A held-back version that does not open any more is pulled again from the server, not dropped.
func TestDamagedHeldBackVersionIsPulledAgain(t *testing.T) {
	server, keys := account(t)
	a, b := newDevice(t, server, keys), newDevice(t, server, keys)
	note := NewNote(TypeNote)
	note.Title = "Draft"
	_ = a.store.Save(note)
	a.sync(t)
	b.sync(t)

	b.store.EditorOpened(note.ID)
	edited := note
	edited.Body = "remote edit"
	_ = a.store.Save(edited)
	a.sync(t)
	b.sync(t)
	_ = b.store.local.Update(func(tx *Tx) error {
		p := tx.TakePending(note.ID)
		if p == nil {
			t.Fatal("no held-back version")
		}
		return tx.PutPending(note.ID, Pending{Seq: p.Seq, Sealed: bytes.Repeat([]byte{1}, len(p.Sealed))})
	})
	b.store.EditorClosed(note.ID)
	b.sync(t)
	if n, _ := b.store.Note(note.ID); n.Body != "remote edit" {
		t.Fatalf("remote edit lost: %+v", n)
	}
}

func TestFirstPullLinksSameNote(t *testing.T) {
	server, keys := account(t)
	a, b := newDevice(t, server, keys), newDevice(t, server, keys)
	for _, d := range []*device{a, b} {
		n := NewNote(TypeNote)
		n.Title, n.Body = "Same", "text"
		_ = d.store.Save(n)
	}
	a.sync(t)
	b.sync(t)
	a.sync(t)
	if len(a.store.Notes()) != 1 || len(b.store.Notes()) != 1 {
		t.Fatalf("duplicates: %d %d", len(a.store.Notes()), len(b.store.Notes()))
	}
}

// The linked note keeps the local content and fields, and the labels of both devices.
func TestFirstPullKeepsLocalNoteAndLabelsOfBoth(t *testing.T) {
	server, keys := account(t)
	a, b := newDevice(t, server, keys), newDevice(t, server, keys)
	n := NewNote(TypeNote)
	n.Title, n.Body, n.Labels, n.Color = "Same", "body text", []string{"Home"}, "#FAAFA9"
	_ = a.store.Save(n)
	a.sync(t)
	twin := NewNote(TypeNote)
	twin.Title, twin.Body, twin.Labels, twin.Color = "Same", "body text", []string{"Work"}, "#AFCCDC"
	twin.Spans, twin.Pinned = []Span{{Start: 0, End: 4, Bold: true}}, true
	_ = b.store.Save(twin)
	b.sync(t)
	if c := b.store.UnsyncedCount(); c != 0 {
		t.Fatalf("unsynced after push: %d", c)
	}
	a.sync(t)
	for _, d := range []*device{a, b} {
		got, ok := d.store.Note(n.ID)
		if !ok || len(d.store.Notes()) != 1 || !slices.Equal(got.Labels, []string{"Work", "Home"}) ||
			got.Color != "#AFCCDC" || !got.Pinned || !reflect.DeepEqual(got.Spans, twin.Spans) {
			t.Fatalf("linked note: %+v (%d notes)", got, len(d.store.Notes()))
		}
		if c := d.store.UnsyncedCount(); c != 0 {
			t.Fatalf("unsynced: %d", c)
		}
	}
}

// An Android voice memo and a photo note, both without title and text, are not linked: they are
// different notes, and a link would keep the reminders of one of them only.
func TestFirstPullDoesNotLinkDifferentAttachments(t *testing.T) {
	server, keys := account(t)
	a, b := newDevice(t, server, keys), newDevice(t, server, keys)
	memo := NewNote(TypeNote)
	memo.Audios = []Audio{{Name: "rec.m4a", Timestamp: 1}}
	memo.Labels, memo.Reminders = []string{"Voice"}, []Reminder{{ID: 1, DateTime: 4102444800000}}
	_ = a.store.Save(memo)
	photo := NewNote(TypeNote)
	photo.Images = []FileAttachment{{LocalName: "photo.jpg", OriginalName: "photo.jpg", MimeType: "image/jpeg"}}
	_ = b.store.Save(photo)
	a.sync(t)
	b.sync(t)
	a.sync(t)
	for _, d := range []*device{a, b} {
		n, ok := d.store.Note(memo.ID)
		if len(d.store.Notes()) != 2 || !ok || len(n.Audios) != 1 || len(n.Labels) != 1 || len(n.Reminders) != 1 {
			t.Fatalf("memo: %+v (%d notes)", n, len(d.store.Notes()))
		}
	}
}

// A note or label deleted before its first push is never sent: the server never had it.
func TestDeletionBeforeFirstPushIsNotSent(t *testing.T) {
	server, keys := account(t)
	a := newDevice(t, server, keys)
	note := NewNote(TypeNote)
	note.Title = "Draft"
	_ = a.store.Save(note)
	_ = a.store.CreateLabel("Gone")
	_ = a.store.DeleteForever(note.ID)
	_ = a.store.DeleteLabel("Gone")
	a.sync(t)
	page, err := NewAPI(server, keys).Changes(context.Background(), 0, 100, 0)
	if err != nil || len(page.Changes) != 0 {
		t.Fatalf("sent: %v %+v", err, page.Changes)
	}
	_ = a.store.local.View(func(tx *Tx) error {
		if len(tx.Records()) != 0 {
			t.Fatalf("rows left: %+v", tx.Records())
		}
		return nil
	})
}

func TestSaveDoesNotBringBackLabelDeletedElsewhere(t *testing.T) {
	server, keys := account(t)
	a, b := newDevice(t, server, keys), newDevice(t, server, keys)
	note := NewNote(TypeNote)
	note.Title, note.Labels = "Plan", []string{"Work"}
	_ = a.store.Save(note)
	a.sync(t)
	b.sync(t)

	b.store.EditorOpened(note.ID)
	_ = a.store.DeleteLabel("Work")
	a.sync(t)
	b.sync(t) // the label deletion applies; the note change waits for the editor
	edited, _ := b.store.Note(note.ID)
	edited.Body = "typed on B"
	if err := b.store.Save(edited); err != nil { // the editor still shows the label
		t.Fatal(err)
	}
	b.store.EditorClosed(note.ID)
	b.sync(t)
	a.sync(t)
	if len(a.store.Labels()) != 0 || len(b.store.Labels()) != 0 {
		t.Fatalf("deleted label came back: %+v %+v", a.store.Labels(), b.store.Labels())
	}
	if n, _ := a.store.Note(note.ID); n.Body != "typed on B" {
		t.Fatalf("edit lost: %+v", n)
	}

	// A label that the user adds to a note is created again.
	other := NewNote(TypeNote)
	other.Title, other.Labels = "New", []string{"Work"}
	_ = b.store.Save(other)
	if l := b.store.Labels(); len(l) != 1 || l[0].Value != "Work" {
		t.Fatalf("added label not created: %+v", l)
	}
}

// The server refuses a whole push for one record over 8 MiB: Save refuses such a note, and push
// leaves one that is already stored and sends the others.
func TestTooLargeNote(t *testing.T) {
	server, keys := account(t)
	a, b := newDevice(t, server, keys), newDevice(t, server, keys)
	big := NewNote(TypeList)
	for range 9 {
		big.Items = append(big.Items, ListItem{Body: strings.Repeat("x", 1<<20)})
	}
	if err := a.store.Save(big); !errors.Is(err, errTooLarge) {
		t.Fatalf("save: %v", err)
	}
	if _, ok := a.store.Note(big.ID); ok {
		t.Fatal("refused note is in memory")
	}
	_ = a.store.local.Update(func(tx *Tx) error {
		return tx.PutLocal("note", big.ID, keys.Seal("note", big.ID, EncodeNote(big)))
	})
	small := NewNote(TypeNote)
	small.Title = "Small"
	_ = a.store.Save(small)
	a.engine.Sync()
	if st := a.engine.Status(); st.Error != errTooLarge.Error() {
		t.Fatalf("status: %+v", st)
	}
	b.sync(t)
	if _, ok := b.store.Note(small.ID); !ok || len(b.store.Notes()) != 1 {
		t.Fatal("the other note did not go")
	}
	_ = a.store.local.View(func(tx *Tx) error {
		if r := tx.Record("note", big.ID); r == nil || r.Dirty == 0 {
			t.Fatal("the large note is not pending")
		}
		return nil
	})
}

// A server restored from an older backup has fewer changes than the cursor: sync stops with a clear error.
func TestBlobLostByServerIsUploadedAgain(t *testing.T) {
	server, keys := account(t)
	a := newDevice(t, server, keys)
	file := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.WriteFile(file, bytes.Repeat([]byte{9}, 20_000), 0o600); err != nil {
		t.Fatal(err)
	}
	att, err := a.store.ImportAttachment(file, "image/jpeg")
	if err != nil {
		t.Fatal(err)
	}
	note := NewNote(TypeNote)
	note.Images = []FileAttachment{att}
	_ = a.store.Save(note)
	a.sync(t)
	ctx, api, id := context.Background(), NewAPI(server, keys), keys.BlobID(att.LocalName)
	if err := api.DeleteBlob(ctx, id); err != nil {
		t.Fatal(err)
	}

	// The note is clean, so the push does not look at its blob, and the check runs once a day.
	a.sync(t)
	if missing, err := api.MissingBlobs(ctx, []string{id}); err != nil || len(missing) != 1 {
		t.Fatalf("missing before: %v %v", missing, err)
	}
	// After an app start, the first sync checks all blobs.
	restarted := &device{a.store, NewEngine(a.store, NewAPI(server, keys))}
	t.Cleanup(restarted.engine.Stop)
	restarted.sync(t)
	if missing, err := api.MissingBlobs(ctx, []string{id}); err != nil || len(missing) != 0 {
		t.Fatalf("missing after: %v %v", missing, err)
	}
	b := newDevice(t, server, keys)
	b.sync(t)
	if data, err := b.store.AttachmentData(att.LocalName); err != nil || len(data) != 20_000 {
		t.Fatalf("attachment on B: %v", err)
	}
}

func TestCursorAhead(t *testing.T) {
	server, keys := account(t)
	a := newDevice(t, server, keys)
	_ = a.store.local.Update(func(tx *Tx) error { return tx.SetCursor(1000) })
	a.engine.Sync()
	if st := a.engine.Status(); !strings.HasPrefix(st.Error, ErrCursorAhead.Error()) || !a.engine.Halted() {
		t.Fatalf("status: %+v", st)
	}
	// Halted: a sync that starts by itself does nothing, also when it could work now.
	_ = a.store.local.Update(func(tx *Tx) error { return tx.SetCursor(0) })
	a.engine.Sync()
	if st := a.engine.Status(); st.Error == "" || st.LastSync != 0 {
		t.Fatalf("halted sync ran: %+v", st)
	}
	// A sync that the user starts runs, and ends the halt.
	a.engine.SyncNow()
	if st := a.engine.Status(); st.Error != "" || a.engine.Halted() {
		t.Fatalf("manual sync: %+v", st)
	}
}

// An unknown sync key (401) halts the sync, and no retry is scheduled.
func TestUnauthorizedHalts(t *testing.T) {
	server := testServer(t)
	a := newDevice(t, server, GenerateKeys()) // no account for this key
	a.engine.Sync()
	if st := a.engine.Status(); !strings.HasPrefix(st.Error, ErrUnauthorized.Error()) || !a.engine.Halted() {
		t.Fatalf("status: %+v", st)
	}
	a.engine.mu.Lock()
	retry := a.engine.retry
	a.engine.mu.Unlock()
	if retry != 0 {
		t.Fatalf("retry scheduled: %v", retry)
	}
}

// A push that the server writes right after the cursor moves the cursor: the pull and the live
// poll do not get it back. A write of another device in between keeps the cursor, so that it
// is pulled.
func TestPushMovesCursorOnlyWithoutGap(t *testing.T) {
	server, keys := account(t)
	a, b := newDevice(t, server, keys), newDevice(t, server, keys)
	ctx, api := context.Background(), NewAPI(server, keys)
	note := NewNote(TypeNote)
	note.Title = "A"
	_ = a.store.Save(note)
	a.sync(t)
	info, err := api.AccountInfo(ctx)
	if err != nil || a.engine.cursor() != info["seq"] {
		t.Fatalf("cursor %d, server seq %v %v", a.engine.cursor(), info["seq"], err)
	}

	other := NewNote(TypeNote)
	other.Title = "B"
	_ = b.store.Save(other)
	b.sync(t)
	edited := note
	edited.Body = "edit"
	_ = a.store.Save(edited)
	before := a.engine.cursor()
	if _, err := a.engine.push(ctx); err != nil {
		t.Fatal(err)
	}
	if a.engine.cursor() != before {
		t.Fatalf("cursor skipped the change of B: %d -> %d", before, a.engine.cursor())
	}
	a.sync(t)
	if _, ok := a.store.Note(other.ID); !ok {
		t.Fatal("the note of B did not arrive")
	}
}

// The live poll wakes for the own push too: it starts no second sync for it, but it does for a
// change of another device.
func TestLivePollSkipsOwnPush(t *testing.T) {
	server, keys := account(t)
	a, b := newDevice(t, server, keys), newDevice(t, server, keys)
	var mu sync.Mutex
	runs := 0
	a.engine.OnStatus = func(st SyncStatus) {
		mu.Lock()
		defer mu.Unlock()
		if st.Syncing {
			runs++
		}
	}
	count := func() int { mu.Lock(); defer mu.Unlock(); return runs }
	a.engine.StartLive()
	time.Sleep(300 * time.Millisecond) // the poll waits on the server
	note := NewNote(TypeNote)
	note.Title = "A"
	_ = a.store.Save(note)
	a.sync(t)
	time.Sleep(time.Second)
	if n := count(); n != 1 {
		t.Fatalf("syncs after own push: %d", n)
	}
	other := NewNote(TypeNote)
	other.Title = "B"
	_ = b.store.Save(other)
	b.sync(t)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if _, ok := a.store.Note(other.ID); ok {
			return
		}
	}
	t.Fatal("the live poll did not get the note of B")
}

// Clean up does not run while a remote version waits for an open editor: that version can use
// a blob that no note in memory uses.
func TestCleanUpWaitsForHeldBackVersion(t *testing.T) {
	server, keys := account(t)
	a, b := newDevice(t, server, keys), newDevice(t, server, keys)
	note := NewNote(TypeNote)
	note.Title = "Draft"
	_ = a.store.Save(note)
	a.sync(t)
	b.sync(t)
	b.store.EditorOpened(note.ID)
	edited := note
	edited.Body = "remote edit"
	_ = a.store.Save(edited)
	a.sync(t)
	b.sync(t)
	if n, err := b.engine.RemoveUnusedServerBlobs(); !errors.Is(err, errNotAllKnown) || n != 0 {
		t.Fatalf("clean up with a held-back version: %d %v", n, err)
	}
	b.store.EditorClosed(note.ID)
	if _, err := b.engine.RemoveUnusedServerBlobs(); err != nil {
		t.Fatalf("clean up after close: %v", err)
	}
}

// The age of server blobs counts on the server clock (Date header), not on this computer.
func TestListBlobsUsesServerTime(t *testing.T) {
	date := time.Date(2020, 5, 1, 12, 0, 0, 0, time.UTC)
	header := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if header {
			w.Header().Set("Date", date.Format(http.TimeFormat))
		} else {
			w.Header()["Date"] = nil
		}
		_, _ = w.Write([]byte(`{"blobs":[{"id":"x","size":1,"created":5}]}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	api := NewAPI(u, GenerateKeys())
	blobs, now, err := api.ListBlobs(context.Background())
	if err != nil || len(blobs) != 1 || !now.Equal(date) {
		t.Fatalf("with Date: %v %v %v", blobs, now, err)
	}
	header = false
	if _, now, err = api.ListBlobs(context.Background()); err != nil || time.Since(now) > time.Minute {
		t.Fatalf("without Date: %v %v", now, err)
	}
}

// A local note that is open in an editor is not linked to a remote note at the first pull: the
// editor would save it again under its old id.
func TestFirstPullSkipsOpenNote(t *testing.T) {
	server, keys := account(t)
	a, b := newDevice(t, server, keys), newDevice(t, server, keys)
	n := NewNote(TypeNote)
	n.Title, n.Body = "Same", "text"
	_ = a.store.Save(n)
	a.sync(t)
	twin := NewNote(TypeNote)
	twin.Title, twin.Body = "Same", "text"
	_ = b.store.Save(twin)
	b.store.EditorOpened(twin.ID)
	b.sync(t)
	if _, ok := b.store.Note(twin.ID); !ok || len(b.store.Notes()) != 2 {
		t.Fatalf("open note linked: %d notes", len(b.store.Notes()))
	}
}

// A held-back deletion loses against a local edit. Closing the editor starts a sync, which
// pushes the edit: the note comes back on the other device.
func TestClosingEditorSyncsHeldBackNote(t *testing.T) {
	server, keys := account(t)
	a, b := newDevice(t, server, keys), newDevice(t, server, keys)
	note := NewNote(TypeNote)
	note.Title = "Draft"
	_ = a.store.Save(note)
	a.sync(t)
	b.sync(t)
	b.store.EditorOpened(note.ID)
	_ = a.store.DeleteForever(note.ID)
	a.sync(t)
	b.sync(t) // the deletion waits for the editor
	edited, _ := b.store.Note(note.ID)
	edited.Body = "typed on B"
	_ = b.store.Save(edited)
	b.sync(t) // held back: not pushed
	syncs := 0
	b.store.OnLocalChange = func() { syncs++ }
	b.store.EditorClosed(note.ID)
	if syncs != 1 {
		t.Fatalf("syncs after close: %d", syncs)
	}
	b.sync(t)
	a.sync(t)
	if n, ok := a.store.Note(note.ID); !ok || n.Body != "typed on B" {
		t.Fatalf("local edit lost: %+v %v", n, ok)
	}
}

// UnsyncedCount is what a disconnect deletes: local changes and attachments not on the server yet.
func TestUnsyncedCount(t *testing.T) {
	server, keys := account(t)
	a := newDevice(t, server, keys)
	file := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.WriteFile(file, []byte("photo"), 0o600); err != nil {
		t.Fatal(err)
	}
	att, err := a.store.ImportAttachment(file, "image/jpeg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.store.ImportAttachment(file, "image/jpeg"); err != nil { // no note uses it
		t.Fatal(err)
	}
	note := NewNote(TypeNote)
	note.Title, note.Labels, note.Images = "Plan", []string{"Work"}, []FileAttachment{att}
	_ = a.store.Save(note)
	draft := NewNote(TypeNote)
	draft.Title = "Draft"
	_ = a.store.Save(draft)
	_ = a.store.DeleteForever(draft.ID) // never on the server
	if n := a.store.UnsyncedCount(); n != 3 {
		t.Fatalf("before sync: %d, want note + label + attachment", n)
	}
	a.sync(t)
	if n := a.store.UnsyncedCount(); n != 0 {
		t.Fatalf("after sync: %d", n)
	}
}
