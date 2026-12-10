package core

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"notallyxyz-server/seal"
)

// TestVectors checks the key handling against testvectors.json of the server.
func TestVectors(t *testing.T) {
	raw, err := os.ReadFile("../../server/testvectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v seal.Vectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	keys, err := ParseKeys(strings.ToLower(v.Display))
	if err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(keys.Raw) != v.SyncKey || keys.Display() != v.Display {
		t.Fatal("sync key")
	}
	if keys.Bearer() != v.AuthToken || hex.EncodeToString(keys.EncKey) != v.EncKey {
		t.Fatal("derived keys")
	}
	for value, id := range v.LabelIDs {
		if keys.LabelID(value) != id {
			t.Fatalf("label id %q", value)
		}
	}
	for name, id := range v.BlobIDs {
		if keys.BlobID(name) != id {
			t.Fatalf("blob id %q", name)
		}
	}
	for _, s := range v.Seal {
		sealed, _ := hex.DecodeString(s.Sealed)
		plain, err := keys.Open(s.Kind, s.ID, sealed)
		if err != nil || hex.EncodeToString(plain) != s.Plain {
			t.Fatalf("vector %s", s.Name)
		}
	}
	if _, err := ParseKeys(v.Display[:len(v.Display)-1] + "0"); err == nil {
		t.Fatal("bad checksum accepted")
	}
	_ = base64.RawURLEncoding
}

const androidNote = `{"v":1,"type":"LIST","folder":"ARCHIVED","color":"#FAAFA9","title":"Shop","pinned":true,
"timestamp":1700000000000,"modifiedTimestamp":1700000001000,"labels":["Home",3],"body":"",
"spans":[{"start":0,"end":4,"bold":true,"italic":false,"monospace":false,"strikethrough":false,"link":true,"linkData":"note://-1/NOTE"},{"start":1}],
"items":[{"body":"Milk","checked":true,"isChild":false,"order":0,"checkedTimestamp":1700000000500},{"body":"Oat","checked":false,"isChild":true}],
"images":[{"localName":"a.jpg","originalName":"cat.jpg","mimeType":"image/jpeg"},{"localName":"../x"}],
"files":[{"name":"b.pdf"}],"audios":[{"name":"c.m4a","duration":1234,"timestamp":1}],
"reminders":[{"id":1,"dateTime":1700000000000,"repetition":{"value":1,"unit":"MONTHS","occurrence":2,"dayOfWeek":3}},{"id":2,"dateTime":5,"repetition":{"value":0,"unit":"DAYS","occurrence":9,"dayOfWeek":3}}],
"viewMode":"READ_ONLY","futureField":{"a":[1,2]},"isPinnedToStatus":false}`

func TestPayloadRoundTrip(t *testing.T) {
	n, ok := DecodeNote("00112233445566778899aabbccddeeff", []byte(androidNote))
	if !ok {
		t.Fatal("decode")
	}
	if n.Type != TypeList || n.Folder != FolderArchived || !n.Pinned || n.ViewMode != "READ_ONLY" {
		t.Fatalf("fields: %+v", n)
	}
	if len(n.Labels) != 1 || len(n.Spans) != 1 || *n.Spans[0].LinkData != "note://-1/NOTE" {
		t.Fatalf("labels/spans: %+v %+v", n.Labels, n.Spans)
	}
	if len(n.Items) != 2 || n.Items[1].Order != nil || *n.Items[0].CheckedTimestamp != 1700000000500 {
		t.Fatalf("items: %+v", n.Items)
	}
	if len(n.Images) != 1 || len(n.Files) != 1 || n.Files[0].OriginalName != "b.pdf" || n.Files[0].MimeType != "application/octet-stream" {
		t.Fatalf("attachments: %+v %+v", n.Images, n.Files)
	}
	r := n.Reminders
	if len(r) != 2 || *r[0].Repetition.Occurrence != 2 || r[1].Repetition.Occurrence != nil || r[1].Repetition.Value != 1 {
		t.Fatalf("reminders: %+v", r)
	}
	if string(n.Extra) != `{"futureField":{"a":[1,2]},"isPinnedToStatus":false}` {
		t.Fatalf("extra: %s", n.Extra)
	}
	enc := string(EncodeNote(n))
	for _, want := range []string{`"futureField":{"a":[1,2]}`, `"v":1`, `"linkData":"note://-1/NOTE"`} {
		if !strings.Contains(enc, want) {
			t.Fatalf("encoded lacks %s: %s", want, enc)
		}
	}
	for _, bad := range []string{"null", `"occurrence":9`, `"nextReminder"`, `"extra"`, `"id":"0011`} {
		if strings.Contains(enc, bad) {
			t.Fatalf("encoded has %s: %s", bad, enc)
		}
	}
	again, _ := DecodeNote(n.ID, []byte(enc))
	if !again.Equal(n) {
		t.Fatal("round trip changed the note")
	}
	if !IsTombstone(tombstone) || IsTombstone([]byte(androidNote)) || IsTombstone([]byte(`{"deleted":false}`)) {
		t.Fatal("tombstone detection")
	}
}

// Like NSNumber (macOS) and org.json (Android): a number with a fraction or an exponent is
// read as its integer part, not as 0.
func TestPayloadNumbersWithFraction(t *testing.T) {
	n, ok := DecodeNote("00112233445566778899aabbccddeeff", []byte(`{"title":"1.5","timestamp":1.7e12,
"modifiedTimestamp":1700000000001.0,"spans":[{"start":0.0,"end":4.9}],"items":[{"body":"a","order":2.0,"checkedTimestamp":5e0}],
"audios":[{"name":"c.m4a","duration":1.5,"timestamp":1e3}],"reminders":[{"id":1.5,"dateTime":1.7e12,"repetition":{"value":3.0,"unit":"DAYS"}}],
"big":12345678901234567890.5}`))
	if !ok || n.Title != "1.5" || n.Timestamp != 1_700_000_000_000 || n.ModifiedTimestamp != 1_700_000_000_001 {
		t.Fatalf("note: %+v", n)
	}
	if len(n.Spans) != 1 || n.Spans[0].Start != 0 || n.Spans[0].End != 4 {
		t.Fatalf("spans: %+v", n.Spans)
	}
	if len(n.Items) != 1 || *n.Items[0].Order != 2 || *n.Items[0].CheckedTimestamp != 5 {
		t.Fatalf("items: %+v", n.Items)
	}
	if len(n.Audios) != 1 || *n.Audios[0].Duration != 1 || n.Audios[0].Timestamp != 1000 {
		t.Fatalf("audios: %+v", n.Audios)
	}
	if r := n.Reminders; len(r) != 1 || r[0].ID != 1 || r[0].DateTime != 1_700_000_000_000 || r[0].Repetition.Value != 3 {
		t.Fatalf("reminders: %+v", r)
	}
	if string(n.Extra) != `{"big":12345678901234567890.5}` {
		t.Fatalf("unknown field changed: %s", n.Extra)
	}
	if l, ok := DecodeLabel("x", []byte(`{"v":1,"value":"Work","order":2.0}`)); !ok || l.Order != 2 {
		t.Fatalf("label: %+v %v", l, ok)
	}
}

// A null unknown key is the same as a missing key, and a color that is not valid is DEFAULT,
// like on Android.
func TestPayloadNullExtraAndBadColor(t *testing.T) {
	n, ok := DecodeNote("00112233445566778899aabbccddeeff", []byte(`{"color":"red","gone":null,"kept":1}`))
	if !ok || n.Color != ColorDefault || string(n.Extra) != `{"kept":1}` {
		t.Fatalf("note: %q %s", n.Color, n.Extra)
	}
	for color, want := range map[string]string{"#FAAFA9": "#FAAFA9", "#80faafa9": "#80faafa9", "#FAAFA": "DEFAULT", "#GGGGGG": "DEFAULT"} {
		if n, _ := DecodeNote("00112233445566778899aabbccddeeff", []byte(`{"color":"`+color+`"}`)); n.Color != want {
			t.Fatalf("%s: %s", color, n.Color)
		}
	}
}

// Unknown keys merge one by one: each side keeps the keys that it changed.
func TestMergeExtraPerKey(t *testing.T) {
	base := NewNote(TypeNote)
	base.Extra = json.RawMessage(`{"a":1,"b":1,"c":1}`)
	local, remote := base, base
	local.Extra = json.RawMessage(`{"a":2,"b":1,"c":1}`)
	remote.Extra = json.RawMessage(`{"a":1,"b":3,"d":4}`)
	if got := string(Merge(&base, local, remote).Note.Extra); got != `{"a":2,"b":3,"d":4}` {
		t.Fatalf("extra: %s", got)
	}
}

// A copy that the UI opens at once has no null lists.
func TestDuplicateIsNormalized(t *testing.T) {
	store, err := OpenNoteStore(t.TempDir(), GenerateKeys())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	note := NewNote(TypeNote)
	note.Title, note.Reminders = "Plan", []Reminder{{ID: 1, DateTime: 5}}
	_ = store.Save(note)
	c, err := store.Duplicate(note.ID)
	if err != nil || c.Reminders == nil || len(c.Reminders) != 0 || c.Title != "Plan (Copy)" {
		t.Fatalf("copy: %+v %v", c, err)
	}
	if enc, _ := json.Marshal(c); strings.Contains(string(enc), "null") {
		t.Fatalf("null in copy: %s", enc)
	}
}

// Notes that do not open with the key are not shown as an empty store: the open fails.
func TestOpenWithOtherKeyFails(t *testing.T) {
	dir, keys := t.TempDir(), GenerateKeys()
	store, err := OpenNoteStore(dir, keys)
	if err != nil {
		t.Fatal(err)
	}
	note := NewNote(TypeNote)
	note.Title = "x"
	_ = store.Save(note)
	store.Close()
	if s, err := OpenNoteStore(dir, GenerateKeys()); err == nil {
		s.Close()
		t.Fatal("opened with another key")
	}
	s, err := OpenNoteStore(dir, keys)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, ok := s.Note(note.ID); !ok {
		t.Fatal("note lost")
	}
}

// A blob file that a power loss cut is missing: it is downloaded again and not uploaded.
func TestShortBlobFileIsMissing(t *testing.T) {
	store, err := OpenLocalStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	_ = os.WriteFile(store.BlobPath("a"), nil, 0o600)
	_ = os.WriteFile(store.BlobPath("b"), make([]byte, seal.SealedSize(0)), 0o600)
	if store.HasBlob("a") || !store.HasBlob("b") || store.HasBlob("c") {
		t.Fatal("HasBlob")
	}
}

// Reminders notify only for notes in the Notes folder, like on Android and macOS.
func TestDueRemindersOnlyInNotes(t *testing.T) {
	now := time.Now()
	var notes []Note
	for _, folder := range []string{FolderNotes, FolderArchived, FolderDeleted} {
		n := NewNote(TypeNote)
		n.Folder, n.Reminders = folder, []Reminder{{ID: 1, DateTime: now.UnixMilli()}}
		notes = append(notes, n)
	}
	due := DueReminders(notes, now.Add(-time.Minute), now.Add(time.Minute))
	if len(due) != 1 || due[0].Folder != FolderNotes {
		t.Fatalf("due: %+v", due)
	}
}

func TestMerge(t *testing.T) {
	base := NewNote(TypeNote)
	base.Title, base.Body, base.Labels = "T", "base", []string{"A"}
	local, remote := base, base
	local.Body, local.Labels, local.Color = "local", []string{"A", "L"}, "#FAAFA9"
	remote.Pinned, remote.Labels, remote.ModifiedTimestamp = true, []string{"A", "R"}, base.ModifiedTimestamp+5
	r := Merge(&base, local, remote)
	if r.ConflictCopy != nil || r.Note.Body != "local" || !r.Note.Pinned || r.Note.Color != "#FAAFA9" ||
		strings.Join(r.Note.Labels, ",") != "A,L,R" || r.Note.ModifiedTimestamp != remote.ModifiedTimestamp {
		t.Fatalf("one-sided merge: %+v", r.Note)
	}
	remote.Body, remote.Reminders = "remote", []Reminder{{ID: 1, DateTime: 1}}
	r = Merge(&base, local, remote)
	if r.ConflictCopy == nil || r.ConflictCopy.Title != "T (conflict)" || r.ConflictCopy.Body != "remote" || r.Note.Body != "local" {
		t.Fatalf("content conflict: %+v", r)
	}
	// The pin and the reminders stay on the note only, else each reminder fires twice.
	if c := r.ConflictCopy; c.Pinned || len(c.Reminders) != 0 || c.Reminders == nil || !r.Note.Pinned || len(r.Note.Reminders) != 1 {
		t.Fatalf("conflict copy: %+v", c)
	}
	local.Body = "remote"
	if r = Merge(&base, local, remote); r.ConflictCopy != nil {
		t.Fatal("same content on both sides is no conflict")
	}
}

// A label change whose transaction fails leaves the notes and labels in memory as on disk.
func TestFailedLabelChangeKeepsMemory(t *testing.T) {
	store, err := OpenNoteStore(t.TempDir(), GenerateKeys())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	note := NewNote(TypeNote)
	note.Title, note.Labels = "Plan", []string{"Work"}
	if err := store.Save(note); err != nil {
		t.Fatal(err)
	}
	// A note whose row cannot be written: the key is longer than bbolt allows.
	bad := NewNote(TypeNote)
	bad.ID, bad.Labels = strings.Repeat("a", 40_000), []string{"Work"}
	store.notes[bad.ID] = bad
	check := func(op string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s did not fail", op)
		}
		if l := store.Labels(); len(l) != 1 || l[0].Value != "Work" {
			t.Fatalf("%s: labels in memory: %+v", op, l)
		}
		if n, _ := store.Note(note.ID); len(n.Labels) != 1 || n.Labels[0] != "Work" {
			t.Fatalf("%s: note in memory: %+v", op, n.Labels)
		}
	}
	check("rename", store.RenameLabel("Work", "Job"))
	check("delete", store.DeleteLabel("Work"))
}

func TestSameText(t *testing.T) {
	a := NewNote(TypeList)
	a.Items = []ListItem{{Body: "Milk"}}
	b := a
	b.Items = []ListItem{{Body: "Milk", Checked: true}}
	if !SameText(a, a) || SameText(a, b) {
		t.Fatal("checked state")
	}
	b = a
	b.Audios = []Audio{{Name: "rec.m4a"}}
	if SameText(a, b) {
		t.Fatal("attachments")
	}
	a.Audios = []Audio{{Name: "rec.m4a", Timestamp: 5}}
	if !SameText(a, b) {
		t.Fatal("same attachment names")
	}
}

func TestReminders(t *testing.T) {
	at := func(y int, m time.Month, d, h int) time.Time { return time.Date(y, m, d, h, 0, 0, 0, time.Local) }
	r := Reminder{DateTime: at(2026, 1, 31, 9).UnixMilli(), Repetition: &Repetition{Value: 1, Unit: "MONTHS"}}
	got, _ := NextNotification(r, at(2026, 2, 1, 0))
	if !got.Equal(at(2026, 2, 28, 9)) {
		t.Fatalf("month clamp: %v", got)
	}
	got, _ = NextNotification(r, at(2026, 3, 1, 0))
	if !got.Equal(at(2026, 3, 31, 9)) {
		t.Fatalf("month after clamp (counts from the start): %v", got)
	}
	two, tue := 2, 3 // 2nd Tuesday
	r.Repetition = &Repetition{Value: 1, Unit: "MONTHS", Occurrence: &two, DayOfWeek: &tue}
	got, _ = NextNotification(r, at(2026, 2, 1, 0))
	if !got.Equal(at(2026, 2, 10, 9)) {
		t.Fatalf("2nd Tuesday: %v", got)
	}
	r.Repetition = &Repetition{Value: 90, Unit: "MINUTES"}
	got, _ = NextNotification(r, at(2026, 1, 31, 12))
	if !got.Equal(at(2026, 1, 31, 13).Add(30 * time.Minute)) { // 9:00 + n × 90 min, strictly after 12:00
		t.Fatalf("minutes: %v", got)
	}
	r.Repetition = nil
	if _, ok := NextNotification(r, at(2026, 2, 1, 0)); ok {
		t.Fatal("past one-time reminder")
	}
}

// Each occurrence counts from the start date: a day that a short month cut comes back.
// The Android ReminderRepetitionTest and mac ModelTests have the same table.
func TestRemindersMonthsCountFromStart(t *testing.T) {
	cases := []struct {
		start string
		value int
		unit  string
		from  string
		next  string
	}{
		{"2025-01-31 09:00", 1, "MONTHS", "2025-02-01 00:00", "2025-02-28 09:00"},
		{"2025-01-31 09:00", 1, "MONTHS", "2025-03-01 00:00", "2025-03-31 09:00"},
		{"2025-01-31 09:00", 1, "MONTHS", "2025-04-01 00:00", "2025-04-30 09:00"},
		{"2025-01-31 09:00", 1, "MONTHS", "2025-05-01 00:00", "2025-05-31 09:00"},
		{"2024-01-31 09:00", 1, "MONTHS", "2024-02-01 00:00", "2024-02-29 09:00"},
		{"2025-01-31 09:00", 2, "MONTHS", "2025-02-01 00:00", "2025-03-31 09:00"},
		{"2025-01-31 09:00", 2, "MONTHS", "2025-04-01 00:00", "2025-05-31 09:00"},
		{"2025-01-31 09:00", 2, "MONTHS", "2025-10-01 00:00", "2025-11-30 09:00"},
		{"2025-08-31 09:00", 1, "MONTHS", "2025-09-01 00:00", "2025-09-30 09:00"},
		{"2025-08-31 09:00", 1, "MONTHS", "2025-10-01 00:00", "2025-10-31 09:00"},
		{"2025-08-31 09:00", 1, "MONTHS", "2026-03-01 00:00", "2026-03-31 09:00"},
		{"2024-02-29 09:00", 1, "YEARS", "2024-03-01 00:00", "2025-02-28 09:00"},
		{"2024-02-29 09:00", 1, "YEARS", "2026-03-01 00:00", "2027-02-28 09:00"},
		{"2024-02-29 09:00", 1, "YEARS", "2027-03-01 00:00", "2028-02-29 09:00"},
		{"2025-03-15 09:00", 1, "MONTHS", "2025-03-16 00:00", "2025-04-15 09:00"},
		{"2025-03-15 09:00", 1, "MONTHS", "2026-01-01 00:00", "2026-01-15 09:00"},
		{"2025-01-31 09:00", 1, "MONTHS", "2025-03-31 08:00", "2025-03-31 09:00"},
		{"2025-01-31 09:00", 1, "MONTHS", "2025-03-31 09:00", "2025-04-30 09:00"},
		{"2025-01-31 09:00", 1, "MONTHS", "2025-03-31 10:00", "2025-04-30 09:00"},
	}
	date := func(s string) time.Time {
		d, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	for _, c := range cases {
		r := Reminder{DateTime: date(c.start).UnixMilli(), Repetition: &Repetition{Value: c.value, Unit: c.unit}}
		if got, ok := NextNotification(r, date(c.from)); !ok || !got.Equal(date(c.next)) {
			t.Errorf("%s every %d %s from %s: got %v, want %s", c.start, c.value, c.unit, c.from, got, c.next)
		}
	}
}

// A value that does not fit in a Duration (value × unit wraps to 0) must not panic.
func TestRemindersHugeInterval(t *testing.T) {
	at := func(y int, m time.Month, d, h int) time.Time { return time.Date(y, m, d, h, 0, 0, 0, time.Local) }
	r := Reminder{DateTime: at(2026, 1, 1, 9).UnixMilli()}
	for _, unit := range []string{"MINUTES", "HOURS"} {
		r.Repetition = &Repetition{Value: 1 << 53, Unit: unit}
		if _, ok := NextNotification(r, at(2026, 2, 1, 0)); ok {
			t.Fatalf("%s: interval too long to repeat", unit)
		}
	}
	for _, unit := range []string{"MONTHS", "YEARS"} {
		for _, value := range []int{math.MaxInt / 12, math.MaxInt / 12 * 2, math.MaxInt} {
			r.Repetition = &Repetition{Value: value, Unit: unit}
			NextNotification(r, at(2026, 2, 1, 0)) // must not panic
		}
	}
	r.Repetition = &Repetition{Value: int(math.MaxInt64 / int64(time.Minute)), Unit: "MINUTES"}
	if got, ok := NextNotification(r, at(2026, 2, 1, 0)); !ok || !got.After(at(2300, 1, 1, 0)) {
		t.Fatalf("longest interval that fits: %v %v", got, ok)
	}
}
