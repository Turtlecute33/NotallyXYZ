package core

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"notallyxyz-server/seal"
)

// NoteStore holds the decrypted notes and labels in memory, backed by the sealed local cache.
// All methods are safe for concurrent use. Callbacks run without the lock held.
type NoteStore struct {
	Keys  Keys
	local *LocalStore

	mu          sync.Mutex
	notes       map[string]Note
	labels      map[string]Label
	openEditors map[string]bool
	cache       blobCache

	// OnChange runs after notes or labels changed for any reason.
	OnChange func()
	// OnLocalChange runs after a local change that waits for a push.
	OnLocalChange func()
}

type memOp struct {
	note   *Note
	label  *Label
	remove string // "note:<id>" or "label:<id>"
}

func OpenNoteStore(dir string, keys Keys) (*NoteStore, error) {
	local, err := OpenLocalStore(dir)
	if err != nil {
		return nil, err
	}
	s := &NoteStore{Keys: keys, local: local, notes: map[string]Note{}, labels: map[string]Label{},
		openEditors: map[string]bool{}, cache: blobCache{max: 64 << 20}}
	var pending map[string]bool
	sealed, opened := 0, 0
	_ = local.View(func(tx *Tx) error {
		for _, r := range tx.Records() {
			if !r.Deleted && r.Sealed != nil {
				sealed++
				if s.loadIntoMemory(r.Kind, r.ID, r.Sealed) {
					opened++
				}
			}
		}
		pending = tx.PendingIDs()
		return nil
	})
	// Not one record opens: the key is not the key of these notes. A sync would mix up two accounts.
	if sealed > 0 && opened == 0 {
		local.Close()
		return nil, errors.New("the saved sync key does not open them")
	}
	// Remote versions held back for an editor when the app quit.
	for id := range pending {
		s.applyPending(id)
	}
	return s, nil
}

func (s *NoteStore) Close() error { return s.local.Close() }

// loadIntoMemory reports whether the record opens with the key.
func (s *NoteStore) loadIntoMemory(kind, id string, sealed []byte) bool {
	plain, err := s.Keys.Open(kind, id, sealed)
	if err != nil {
		return false
	}
	switch kind {
	case "note":
		if n, ok := DecodeNote(id, plain); ok {
			s.notes[id] = n
		}
	case "label":
		if l, ok := DecodeLabel(id, plain); ok {
			s.labels[id] = l
		}
	}
	return true
}

// hasUnreadableNotes reports whether a stored note is not in memory (it did not open at start).
func (s *NoteStore) hasUnreadableNotes() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	found := false
	_ = s.local.View(func(tx *Tx) error {
		for _, r := range tx.Records() {
			if _, ok := s.notes[r.ID]; r.Kind == "note" && !r.Deleted && r.Sealed != nil && !ok {
				found = true
			}
		}
		return nil
	})
	return found
}

func (s *NoteStore) emit(local bool) {
	if s.OnChange != nil {
		s.OnChange()
	}
	if local && s.OnLocalChange != nil {
		s.OnLocalChange()
	}
}

// Queries

// Notes returns all notes; NextReminder is set for the UI.
func (s *NoteStore) Notes() []Note {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	out := make([]Note, 0, len(s.notes))
	for _, n := range s.notes {
		if next, ok := NextReminder(n, now); ok {
			n.NextReminder = next.UnixMilli()
		}
		out = append(out, n)
	}
	return out
}

func (s *NoteStore) Note(id string) (Note, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.notes[id]
	return n, ok
}

// Labels in the NotallyX drawer order: order descending, then name.
func (s *NoteStore) Labels() []Label {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Label, 0, len(s.labels))
	for _, l := range s.labels {
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Order != out[j].Order {
			return out[i].Order > out[j].Order
		}
		return out[i].Value < out[j].Value
	})
	return out
}

// Local changes

func (s *NoteStore) sealNote(n Note) []byte   { return s.Keys.Seal("note", n.ID, EncodeNote(n)) }
func (s *NoteStore) sealLabel(l Label) []byte { return s.Keys.Seal("label", l.ID, EncodeLabel(l)) }

// maxBodyLength is the longest body that Android can store, in UTF-16 units (PROTOCOL.md §5).
const maxBodyLength = 393_216

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// maxRecordBytes is the largest sealed record that the server accepts (PROTOCOL.md §6). The
// server refuses a whole push for one larger record.
const maxRecordBytes = 8 << 20

// maxBlobBytes is the default attachment limit of the server (MAX_BLOB_MB). Import reads the file into memory.
const maxBlobBytes = 100 << 20

var errTooLarge = errors.New("A note is larger than 8 MB and cannot sync. Make it shorter.")

func (s *NoteStore) Save(n Note) error {
	s.mu.Lock()
	changed, err := s.saveLocked(n)
	s.mu.Unlock()
	if changed {
		s.emit(true)
	}
	return err
}

// Update changes fields of the current version of a note, not of an older copy in the UI that
// would undo a remote edit. change must not modify slices in place.
func (s *NoteStore) Update(id string, change func(*Note)) error {
	s.mu.Lock()
	n, ok := s.notes[id]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("note not found")
	}
	change(&n)
	changed, err := s.saveLocked(n)
	s.mu.Unlock()
	if changed {
		s.emit(true)
	}
	return err
}

// saveLocked stores a local change while s.mu is held. It reports whether the note changed.
func (s *NoteStore) saveLocked(n Note) (bool, error) {
	if !isValidID(n.ID) {
		return false, fmt.Errorf("invalid note id")
	}
	n.normalize()
	old, ok := s.notes[n.ID]
	if ok && old.Equal(n) {
		return false, nil
	}
	// Only a body that grows past the limit is refused. Other changes of a longer note are saved.
	if size := utf16Len(n.Body); size > maxBodyLength && (!ok || size > utf16Len(old.Body)) {
		return false, fmt.Errorf("The text is longer than %d characters.", maxBodyLength)
	}
	sealed := s.sealNote(n)
	if len(sealed) > maxRecordBytes {
		return false, errTooLarge
	}
	var ops []memOp
	err := s.local.Update(func(tx *Tx) error {
		if err := tx.PutLocal("note", n.ID, sealed); err != nil {
			return err
		}
		for _, name := range n.Labels {
			// A deleted label is not created again for a note that already had it (a deletion on another
			// device). The note keeps the name, as on Android. A label that this save adds is created.
			if ok && slices.Contains(old.Labels, name) {
				if r := tx.Record("label", s.Keys.LabelID(strings.TrimSpace(name))); r != nil && r.Deleted {
					continue
				}
			}
			if err := s.createLabel(tx, name, &ops); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	s.finish(ops)
	s.notes[n.ID] = n
	return true, nil
}

func (s *NoteStore) DeleteForever(ids ...string) error {
	s.mu.Lock()
	var removed []string
	err := s.local.Update(func(tx *Tx) error {
		for _, id := range ids {
			if _, ok := s.notes[id]; !ok {
				continue
			}
			if err := tx.PutLocal("note", id, nil); err != nil {
				return err
			}
			removed = append(removed, id)
		}
		return nil
	})
	if err == nil {
		for _, id := range removed {
			delete(s.notes, id)
		}
	}
	s.mu.Unlock()
	if err == nil && len(removed) > 0 {
		s.emit(true)
	}
	return err
}

func (s *NoteStore) EmptyBin() error {
	s.mu.Lock()
	var ids []string
	for id, n := range s.notes {
		if n.Folder == FolderDeleted {
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()
	return s.DeleteForever(ids...)
}

func (s *NoteStore) Duplicate(id string) (Note, error) {
	original, ok := s.Note(id)
	if !ok {
		return Note{}, fmt.Errorf("note not found")
	}
	c := original
	c.ID = RandomID()
	c.Title = "Copy"
	if original.Title != "" {
		c.Title = original.Title + " (Copy)"
	}
	c.Timestamp = Now()
	c.ModifiedTimestamp = c.Timestamp
	c.Reminders = nil
	c.Labels = append([]string{}, original.Labels...)
	c.normalize() // the UI opens the returned note: no null lists
	return c, s.Save(c)
}

// Labels

// createLabel adds the label change to ops; the caller applies ops after the commit.
func (s *NoteStore) createLabel(tx *Tx, value string, ops *[]memOp) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	id := s.Keys.LabelID(value)
	if _, ok := s.labels[id]; ok {
		return nil
	}
	order := -1
	for _, l := range s.labels {
		order = max(order, l.Order)
	}
	for _, op := range *ops {
		if op.label != nil {
			if op.label.ID == id {
				return nil
			}
			order = max(order, op.label.Order)
		}
	}
	l := Label{ID: id, Value: value, Order: order + 1}
	if err := tx.PutLocal("label", id, s.sealLabel(l)); err != nil {
		return err
	}
	*ops = append(*ops, memOp{label: &l})
	return nil
}

func (s *NoteStore) CreateLabel(value string) error {
	s.mu.Lock()
	var ops []memOp
	err := s.local.Update(func(tx *Tx) error { return s.createLabel(tx, value, &ops) })
	if err == nil {
		s.finish(ops)
	}
	s.mu.Unlock()
	if err == nil {
		s.emit(true)
	}
	return err
}

// RenameLabel renames the label in every note, like NotallyX CommonDao.updateLabel.
func (s *NoteStore) RenameLabel(old, value string) error {
	value = strings.TrimSpace(value)
	s.mu.Lock()
	oldLabel, ok := s.labels[s.Keys.LabelID(old)]
	if value == "" || value == old || !ok {
		s.mu.Unlock()
		return nil
	}
	var ops []memOp
	err := s.local.Update(func(tx *Tx) error {
		id := s.Keys.LabelID(value)
		if _, exists := s.labels[id]; !exists {
			l := Label{ID: id, Value: value, Order: oldLabel.Order}
			if err := tx.PutLocal("label", id, s.sealLabel(l)); err != nil {
				return err
			}
			ops = append(ops, memOp{label: &l})
		}
		if err := tx.PutLocal("label", oldLabel.ID, nil); err != nil {
			return err
		}
		ops = append(ops, memOp{remove: "label:" + oldLabel.ID})
		return s.relabel(tx, old, value, &ops)
	})
	if err == nil {
		s.finish(ops)
	}
	s.mu.Unlock()
	if err == nil {
		s.emit(true)
	}
	return err
}

// DeleteLabel removes the label from every note, like NotallyX CommonDao.deleteLabel.
func (s *NoteStore) DeleteLabel(value string) error {
	s.mu.Lock()
	var ops []memOp
	err := s.local.Update(func(tx *Tx) error {
		id := s.Keys.LabelID(value)
		if _, ok := s.labels[id]; ok {
			if err := tx.PutLocal("label", id, nil); err != nil {
				return err
			}
			ops = append(ops, memOp{remove: "label:" + id})
		}
		return s.relabel(tx, value, "", &ops)
	})
	if err == nil {
		s.finish(ops)
	}
	s.mu.Unlock()
	if err == nil {
		s.emit(true)
	}
	return err
}

// relabel replaces (or with "" removes) a label in all notes. The changes go to ops.
func (s *NoteStore) relabel(tx *Tx, old, value string, ops *[]memOp) error {
	for id, n := range s.notes {
		found := false
		var labels []string
		for _, l := range n.Labels {
			if l == old {
				found = true
				l = value
			}
			if l != "" && !slices.Contains(labels, l) {
				labels = append(labels, l)
			}
		}
		if !found {
			continue
		}
		n.Labels = labels
		n.normalize()
		if err := tx.PutLocal("note", id, s.sealNote(n)); err != nil {
			return err
		}
		*ops = append(*ops, memOp{note: &n})
	}
	return nil
}

// Attachments

func newUUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// ImportAttachment seals a file into the blob cache. The local name is a UUID, like Android.
func (s *NoteStore) ImportAttachment(path, mimeType string) (FileAttachment, error) {
	st, err := os.Stat(path)
	if err != nil {
		return FileAttachment{}, err
	}
	if st.Size() > maxBlobBytes || seal.SealedSize(int(st.Size())) > maxBlobBytes {
		return FileAttachment{}, fmt.Errorf("%s is larger than 100 MB.", filepath.Base(path))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return FileAttachment{}, err
	}
	localName := newUUID() + strings.ToLower(filepath.Ext(path))
	if !IsSafeFileName(localName) {
		localName = newUUID()
	}
	id := s.Keys.BlobID(localName)
	if err := writeFileAtomic(s.local.BlobPath(id), s.Keys.Seal("blob", id, data)); err != nil {
		return FileAttachment{}, err
	}
	s.mu.Lock()
	err = s.local.Update(func(tx *Tx) error { return tx.AddBlob(id, false) })
	s.mu.Unlock()
	return FileAttachment{LocalName: localName, OriginalName: filepath.Base(path), MimeType: mimeType}, err
}

func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	// On disk before the rename: a power loss must not leave an empty blob.
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// AttachmentData returns the decrypted attachment, or an error if it is not downloaded yet.
func (s *NoteStore) AttachmentData(localName string) ([]byte, error) {
	id := s.Keys.BlobID(localName)
	if data, ok := s.cache.get(id); ok {
		return data, nil
	}
	sealed, err := os.ReadFile(s.local.BlobPath(id))
	if err != nil {
		return nil, err
	}
	data, err := s.Keys.Open("blob", id, sealed)
	if err != nil {
		return nil, err
	}
	s.cache.put(id, data)
	return data, nil
}

func (s *NoteStore) ReferencedBlobIDs() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.referencedLocked()
}

// referencedLocked is ReferencedBlobIDs while s.mu is held.
func (s *NoteStore) referencedLocked() map[string]bool {
	out := map[string]bool{}
	for _, n := range s.notes {
		for _, name := range n.AttachmentNames() {
			out[s.Keys.BlobID(name)] = true
		}
	}
	return out
}

// UnsyncedCount is the number of local changes that are not on the server yet: changed notes
// and labels, and attachments of notes that are not uploaded. A disconnect deletes them.
func (s *NoteStore) UnsyncedCount() int {
	referenced := s.ReferencedBlobIDs()
	count := 0
	_ = s.local.View(func(tx *Tx) error {
		for _, r := range tx.Records() {
			// A deletion of a record that the server never had loses nothing.
			if r.Dirty > 0 && !(r.Deleted && r.Seq == 0) {
				count++
			}
		}
		for _, id := range tx.PendingBlobs() {
			if referenced[id] {
				count++
			}
		}
		return nil
	})
	return count
}

// Editors

// EditorOpened: remote versions of this note wait until the editor closes (PROTOCOL.md §7).
func (s *NoteStore) EditorOpened(id string) {
	s.mu.Lock()
	s.openEditors[id] = true
	s.mu.Unlock()
}

// EditorClosed removes the note if it is empty (like NotallyX) and merges a waiting remote version.
func (s *NoteStore) EditorClosed(id string) {
	s.mu.Lock()
	delete(s.openEditors, id)
	n, ok := s.notes[id]
	s.mu.Unlock()
	if ok && n.IsEmpty() {
		_ = s.DeleteForever(id)
	}
	s.applyPending(id)
}

// blobCache keeps recently used decrypted attachments in memory only.
type blobCache struct {
	mu    sync.Mutex
	max   int
	size  int
	order []string
	data  map[string][]byte
}

func (c *blobCache) get(id string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d, ok := c.data[id]
	return d, ok
}

func (c *blobCache) put(id string, d []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(d) > c.max/4 {
		return
	}
	if c.data == nil {
		c.data = map[string][]byte{}
	}
	if _, ok := c.data[id]; ok {
		return
	}
	c.data[id] = d
	c.order = append(c.order, id)
	c.size += len(d)
	for c.size > c.max && len(c.order) > 0 {
		old := c.order[0]
		c.order = c.order[1:]
		c.size -= len(c.data[old])
		delete(c.data, old)
	}
}
