package core

import (
	"context"
	"crypto/tls"
	"errors"
	"net/url"
	"os"
	"slices"
	"sync"
	"time"
)

// SyncStatus is shown in the UI.
type SyncStatus struct {
	Syncing  bool   `json:"syncing"`
	LastSync int64  `json:"lastSync"` // ms, 0 = never
	Error    string `json:"error"`
}

// Engine runs pull, push, blobs and live updates (PROTOCOL.md §6–7).
type Engine struct {
	API   *API
	store *NoteStore

	mu        sync.Mutex
	runMu     sync.Mutex // one runOnce at a time
	emitMu    sync.Mutex // one status event at a time, so that the UI gets the newest status last
	status    SyncStatus
	running   bool
	again     bool
	retry     time.Duration // wait before the next try after a failed sync; 0 after a full sync
	blobCheck time.Time     // last check of all blobs (PROTOCOL.md §6, Blobs); zero after an app start; under runMu
	scheduled *time.Timer
	liveStop  context.CancelFunc
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	// halted: the server refused this device (401, or 409 cursor_ahead). No sync starts by itself
	// and the live poll waits, until a sync that the user starts gets past it (PROTOCOL.md §6).
	halted bool
	resume chan struct{} // closed when halted ends

	// OnStatus runs after the status changed.
	OnStatus func(SyncStatus)
}

const (
	maxBatchBytes = 16 << 20
	maxBatchCount = 200
)

func NewEngine(store *NoteStore, api *API) *Engine {
	ctx, cancel := context.WithCancel(context.Background())
	return &Engine{API: api, store: store, ctx: ctx, cancel: cancel}
}

func (e *Engine) Status() SyncStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.status
}

func (e *Engine) setStatus(fn func(*SyncStatus)) {
	e.mu.Lock()
	fn(&e.status)
	e.mu.Unlock()
	e.emitStatus()
}

// emitStatus sends the current status. Two runs can send at the same time: the lock makes the
// last event hold the newest status.
func (e *Engine) emitStatus() {
	e.emitMu.Lock()
	defer e.emitMu.Unlock()
	if e.OnStatus != nil {
		e.OnStatus(e.Status())
	}
}

// isHalt: after these errors the client stops syncing and shows the error (PROTOCOL.md §6–7).
func isHalt(err error) bool { return errors.Is(err, ErrCursorAhead) || errors.Is(err, ErrUnauthorized) }

// halt and unhalt change the halted state. The caller holds e.mu.
func (e *Engine) halt() {
	if !e.halted {
		e.halted, e.resume = true, make(chan struct{})
	}
}

func (e *Engine) unhalt() {
	if e.halted {
		e.halted = false
		close(e.resume)
	}
}

// Halted reports whether the sync stopped after the server refused this device.
func (e *Engine) Halted() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.halted
}

// Stop cancels all network work and waits for it.
func (e *Engine) Stop() {
	e.mu.Lock()
	if e.scheduled != nil {
		e.scheduled.Stop()
	}
	e.cancel() // under e.mu: Sync and StartLive check ctx and add to wg under e.mu
	e.mu.Unlock()
	e.wg.Wait()
}

// Schedule runs a sync after a short pause (debounced local edits).
func (e *Engine) Schedule(after time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctx.Err() != nil {
		return
	}
	if e.scheduled != nil {
		e.scheduled.Stop()
	}
	e.scheduled = time.AfterFunc(after, func() { e.Sync() })
}

// Sync runs one sync; a call during a sync runs it again afterwards. It does nothing while the
// sync is halted.
func (e *Engine) Sync() { e.sync(false) }

// SyncNow is a sync that the user started. It runs also while the sync is halted.
func (e *Engine) SyncNow() { e.sync(true) }

func (e *Engine) sync(manual bool) {
	e.mu.Lock()
	if e.ctx.Err() != nil || (e.halted && !manual) {
		e.mu.Unlock()
		return
	}
	if e.running {
		e.again = true
		e.mu.Unlock()
		return
	}
	e.running = true
	e.wg.Add(1)
	e.mu.Unlock()
	defer e.wg.Done()
	e.setStatus(func(s *SyncStatus) { s.Syncing = true })
	for {
		e.runMu.Lock()
		done, err := e.runOnce(e.ctx)
		e.runMu.Unlock()
		canceled := errors.Is(err, context.Canceled)
		halt := isHalt(err)
		e.mu.Lock()
		if !canceled {
			if err != nil {
				e.status.Error = errorText(err)
			} else {
				e.status.Error, e.status.LastSync = "", Now()
			}
		}
		again := e.again && !canceled && !halt
		e.again = false
		retry := time.Duration(0)
		if !again {
			if halt {
				e.halt()
			} else if !canceled {
				e.unhalt()
			}
			// After a failure, or with changes left after conflicts, try again: 5 s, doubling to 5 min.
			// Not after a halt: only the user starts the next sync.
			if (err == nil && done) || halt {
				e.retry = 0
			} else {
				e.retry = min(max(2*e.retry, 5*time.Second), 5*time.Minute)
			}
			retry = e.retry
			e.status.Syncing = false
			// In the same locked section as the check: a Sync call after it starts a new run, and
			// the status and the retry of this run do not change that run.
			e.running = false
		}
		e.mu.Unlock()
		e.emitStatus()
		if !again {
			if retry > 0 {
				e.Schedule(retry)
			}
			return
		}
	}
}

// errorText is the sync error for the UI, without Go internals.
func errorText(err error) string {
	var h *HTTPError
	var u *url.Error
	var cert *tls.CertificateVerificationError
	switch {
	case isHalt(err):
		return err.Error() + " Sync stopped. Click Sync now to try again."
	case errors.As(err, &cert):
		return "The certificate of the server is not valid."
	case errors.As(err, &u):
		return "Offline: the server cannot be reached."
	case errors.As(err, &h) && h.Code == "quota_exceeded":
		return "The account on the server is full."
	case errors.As(err, &h) && h.Status >= 500:
		return "The server has a problem. The app tries again later."
	}
	return err.Error()
}

// runOnce runs pull, push and blobs. done is false if local changes are left after conflicts.
func (e *Engine) runOnce(ctx context.Context) (done bool, err error) {
	if err := e.pull(ctx); err != nil {
		return false, err
	}
	var tooLarge error
	conflict := false
	for range 3 {
		// A note over the server limit stays here; the other changes still go.
		if conflict, err = e.push(ctx); errors.Is(err, errTooLarge) {
			tooLarge, err = err, nil
		}
		if err != nil {
			return false, err
		}
		if !conflict {
			break
		}
		if err := e.pull(ctx); err != nil { // conflicts: merge, then push again
			return false, err
		}
	}
	e.downloadMissingBlobs(ctx)
	// Under the store lock: a save in between could use a blob again that the prune removes.
	e.store.mu.Lock()
	referenced := e.store.referencedLocked()
	err = e.store.local.Update(func(tx *Tx) error { return tx.PruneBlobs(referenced) })
	e.store.mu.Unlock()
	if err != nil {
		return false, err
	}
	// Blobs that the server lost are uploaded again: once after an app start, then once a day.
	if time.Since(e.blobCheck) > 24*time.Hour && !e.hasDirty() {
		var ids []string
		for id := range referenced {
			if e.store.local.HasBlob(id) {
				ids = append(ids, id)
			}
		}
		if err := e.uploadMissing(ctx, ids); err != nil {
			return false, err
		}
		e.blobCheck = time.Now()
	}
	return !conflict, tooLarge
}

// hasDirty reports whether local changes wait for a push.
func (e *Engine) hasDirty() bool {
	pending := false
	_ = e.store.local.View(func(tx *Tx) error {
		for _, r := range tx.Records() {
			pending = pending || r.Dirty > 0
		}
		return nil
	})
	return pending
}

func (e *Engine) cursor() int64 {
	var cursor int64
	_ = e.store.local.View(func(tx *Tx) error { cursor = tx.Cursor(); return nil })
	return cursor
}

func (e *Engine) pull(ctx context.Context) error {
	for {
		page, err := e.API.Changes(ctx, e.cursor(), 500, 0)
		if err != nil {
			return err
		}
		if err := e.store.ApplyRemote(page.Changes, page.Seq); err != nil {
			return err
		}
		if !page.More {
			return nil
		}
	}
}

// push sends local changes. It reports true if the server reported conflicts, and errTooLarge
// after it sent all other changes if a record is over the server limit.
func (e *Engine) push(ctx context.Context) (bool, error) {
	var dirty, unknown []Record
	held := e.store.heldBack()
	_ = e.store.local.View(func(tx *Tx) error {
		for _, r := range tx.Records() {
			switch {
			case r.Dirty == 0 || (r.Kind == "note" && held[r.ID]):
			case r.Deleted && r.Seq == 0:
				unknown = append(unknown, r)
			case r.Deleted || r.Sealed != nil:
				dirty = append(dirty, r)
			}
		}
		return nil
	})
	// The server never had these records: the deletion is not sent, the row goes.
	if len(unknown) > 0 {
		e.store.mu.Lock()
		err := e.store.local.Update(func(tx *Tx) error {
			for _, r := range unknown {
				if cur := tx.Record(r.Kind, r.ID); cur != nil && cur.Deleted && cur.Seq == 0 {
					if err := tx.DeleteRow(r.Kind, r.ID); err != nil {
						return err
					}
				}
			}
			return nil
		})
		e.store.mu.Unlock()
		if err != nil {
			return false, err
		}
	}
	if len(dirty) == 0 {
		return false, nil
	}
	if err := e.uploadBlobs(ctx, dirty); err != nil {
		return false, err
	}
	conflict, tooLarge := false, false
	var batch []Record
	var out []OutgoingChange
	bytes := 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		results, err := e.API.Push(ctx, out)
		if err != nil {
			return err
		}
		sent := batch
		batch, out, bytes = nil, nil, 0
		e.store.mu.Lock()
		defer e.store.mu.Unlock()
		return e.store.local.Update(func(tx *Tx) error {
			var seqs []int64
			for _, res := range results {
				for _, r := range sent {
					if r.Kind != res.Kind || r.ID != res.ID {
						continue
					}
					if res.Conflict {
						conflict = true
					} else if err := tx.MarkPushed(r.Kind, r.ID, res.Seq, r.Dirty, r.Sealed); err != nil {
						return err
					} else {
						seqs = append(seqs, res.Seq)
					}
				}
			}
			// The server gives each write the next seq. If these follow the cursor without a gap, no
			// other device wrote in between: the cursor skips this push, and the next pull and the
			// live poll do not get it back.
			cursor := tx.Cursor()
			slices.Sort(seqs)
			if len(seqs) == 0 || len(seqs) != len(sent) {
				return nil
			}
			for i, s := range seqs {
				if s != cursor+1+int64(i) {
					return nil
				}
			}
			return tx.SetCursor(cursor + int64(len(seqs)))
		})
	}
	for _, r := range dirty {
		// A deletion carries a sealed tombstone, so that the server cannot fake one.
		data := r.Sealed
		if r.Deleted {
			data = e.store.Keys.Seal(r.Kind, r.ID, tombstone)
		}
		// The server refuses the whole request for one record over its limit.
		if len(data) > maxRecordBytes {
			tooLarge = true
			continue
		}
		if len(batch) > 0 && (bytes+len(data) > maxBatchBytes || len(batch) >= maxBatchCount) {
			if err := flush(); err != nil {
				return false, err
			}
		}
		batch = append(batch, r)
		out = append(out, OutgoingChange{Kind: r.Kind, ID: r.ID, Base: r.Seq, Data: data})
		bytes += len(data)
	}
	if err := flush(); err != nil {
		return false, err
	}
	if tooLarge {
		return conflict, errTooLarge
	}
	return conflict, nil
}

// uploadBlobs uploads the attachments of the pushed notes that the server does not have: new
// ones, and ones that the clean-up of another device removed. Blobs go up before the notes.
func (e *Engine) uploadBlobs(ctx context.Context, records []Record) error {
	var ids []string
	seen := map[string]bool{}
	for _, r := range records {
		n, ok := e.store.Note(r.ID)
		if r.Kind != "note" || r.Deleted || !ok {
			continue
		}
		for _, name := range n.AttachmentNames() {
			if id := e.store.Keys.BlobID(name); !seen[id] && e.store.local.HasBlob(id) {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	return e.uploadMissing(ctx, ids)
}

// uploadMissing uploads the blobs of ids that the server does not have.
func (e *Engine) uploadMissing(ctx context.Context, ids []string) error {
	pending := map[string]bool{}
	_ = e.store.local.View(func(tx *Tx) error {
		for _, id := range tx.PendingBlobs() {
			pending[id] = true
		}
		return nil
	})
	for len(ids) > 0 {
		chunk := ids[:min(len(ids), 1000)]
		ids = ids[len(chunk):]
		missing, err := e.API.MissingBlobs(ctx, chunk)
		if err != nil {
			return err
		}
		isMissing := map[string]bool{}
		for _, id := range missing {
			isMissing[id] = true
		}
		var uploaded []string
		for _, id := range chunk {
			if isMissing[id] {
				if err := e.API.PutBlob(ctx, id, e.store.local.BlobPath(id)); err != nil {
					var h *HTTPError
					if !errors.As(err, &h) || h.Status != 413 {
						return err
					}
					continue // larger than the server allows: stays on this device only, and pending
				}
			}
			if pending[id] {
				uploaded = append(uploaded, id)
			}
		}
		if len(uploaded) == 0 {
			continue
		}
		e.store.mu.Lock()
		err = e.store.local.Update(func(tx *Tx) error {
			for _, id := range uploaded {
				if err := tx.MarkUploaded(id); err != nil {
					return err
				}
			}
			return nil
		})
		e.store.mu.Unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) downloadMissingBlobs(ctx context.Context) {
	downloaded := false
	for id := range e.store.ReferencedBlobIDs() {
		if ctx.Err() != nil {
			break
		}
		if e.store.local.HasBlob(id) {
			continue
		}
		// A blob that does not open is not stored.
		verify := func(path string) error {
			sealed, err := os.ReadFile(path)
			if err == nil {
				_, err = e.store.Keys.Open("blob", id, sealed)
			}
			return err
		}
		if err := e.API.GetBlob(ctx, id, e.store.local.BlobPath(id), verify); err != nil {
			continue // not uploaded yet by the other device, or damaged; retried on the next sync
		}
		e.store.mu.Lock()
		_ = e.store.local.Update(func(tx *Tx) error { return tx.AddBlob(id, true) })
		e.store.mu.Unlock()
		downloaded = true
	}
	if downloaded {
		e.store.emit(false)
	}
}

// StartLive long-polls for changes while the app runs. Backs off on errors.
func (e *Engine) StartLive() {
	e.mu.Lock()
	if e.liveStop != nil || e.ctx.Err() != nil {
		e.mu.Unlock()
		return
	}
	ctx, stop := context.WithCancel(e.ctx)
	e.liveStop = stop
	e.wg.Add(1)
	e.mu.Unlock()
	go func() {
		defer e.wg.Done()
		delay := 5 * time.Second
		for ctx.Err() == nil {
			// While the sync is halted, no request goes to the server.
			e.mu.Lock()
			halted, resume := e.halted, e.resume
			e.mu.Unlock()
			if halted {
				select {
				case <-ctx.Done():
					return
				case <-resume:
				}
				delay = 5 * time.Second
				continue
			}
			cursor := e.cursor()
			page, err := e.API.Changes(ctx, cursor, 1, 25)
			if isHalt(err) {
				e.mu.Lock()
				e.halt()
				e.status.Error = errorText(err)
				e.mu.Unlock()
				e.emitStatus()
				continue
			}
			progress := err == nil
			if progress && len(page.Changes) > 0 {
				// A sync that runs can apply the change, or the change is its own push coming back.
				// Wait for it, then sync only if the cursor is still before the change.
				e.runMu.Lock()
				e.runMu.Unlock()
				if e.cursor() < page.Seq {
					e.Sync()
					// Sync returns at once while another sync runs: wait for that one.
					e.runMu.Lock()
					e.runMu.Unlock()
				}
				progress = e.cursor() != cursor
			}
			if progress {
				delay = 5 * time.Second
				continue
			}
			// An error, or a sync that did not apply the change: wait, else the same poll repeats at once.
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			delay = min(delay*2, 5*time.Minute)
		}
	}()
}

var errNotAllKnown = errors.New("Clean up cannot run now: a note on this computer waits for a change from another device. Close all notes and try again.")

// RemoveUnusedServerBlobs deletes server blobs that no note references and that are older
// than 24 hours, only after a full sync with nothing pending (PROTOCOL.md §6, Blobs).
func (e *Engine) RemoveUnusedServerBlobs() (int, error) {
	// Like Sync: Stop waits for it, and it does not start after Stop (the store closes).
	e.mu.Lock()
	ctx := e.ctx
	if ctx.Err() != nil {
		e.mu.Unlock()
		return 0, ctx.Err()
	}
	e.wg.Add(1)
	e.mu.Unlock()
	defer e.wg.Done()
	e.runMu.Lock()
	defer e.runMu.Unlock()
	if _, err := e.runOnce(ctx); err != nil {
		return 0, err
	}
	if e.hasDirty() {
		return 0, nil
	}
	// A held-back remote version, or a note that does not open here, can use a blob that no note
	// in memory uses.
	if len(e.store.heldBack()) > 0 || e.store.hasUnreadableNotes() {
		return 0, errNotAllKnown
	}
	referenced := e.store.ReferencedBlobIDs()
	blobs, now, err := e.API.ListBlobs(ctx)
	if err != nil {
		return 0, err
	}
	// The age counts on the server clock: the clock of this computer can be wrong.
	cutoff := now.Unix() - 24*3600
	removed := 0
	for _, b := range blobs {
		if !referenced[b.ID] && b.Created < cutoff {
			if err := e.API.DeleteBlob(ctx, b.ID); err != nil {
				return removed, err
			}
			removed++
		}
	}
	return removed, nil
}
