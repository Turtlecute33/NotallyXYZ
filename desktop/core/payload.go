package core

import (
	"bytes"
	"encoding/json"
	"math"
	"path"
	"strconv"
	"strings"
)

var noteKeys = map[string]bool{
	"v": true, "type": true, "folder": true, "color": true, "title": true, "pinned": true,
	"timestamp": true, "modifiedTimestamp": true, "labels": true, "body": true, "spans": true,
	"items": true, "images": true, "files": true, "audios": true, "reminders": true, "viewMode": true,
}

// tombstone is the sealed payload of a deletion (PROTOCOL.md §5). The server cannot make it.
var tombstone = []byte(`{"v":1,"deleted":true}`)

// IsTombstone reports whether an opened payload is a deletion.
func IsTombstone(plain []byte) bool {
	var p struct {
		Deleted *bool `json:"deleted"`
	}
	return json.Unmarshal(plain, &p) == nil && p.Deleted != nil && *p.Deleted
}

// EncodeNote returns the note payload. Null values are omitted, like org.json on Android.
func EncodeNote(n Note) []byte {
	n.normalize()
	m := map[string]any{}
	var extra map[string]json.RawMessage
	_ = json.Unmarshal(n.Extra, &extra)
	for k, v := range extra {
		m[k] = v
	}
	m["v"] = 1
	m["type"] = n.Type
	m["folder"] = n.Folder
	m["color"] = n.Color
	m["title"] = n.Title
	m["pinned"] = n.Pinned
	m["timestamp"] = n.Timestamp
	m["modifiedTimestamp"] = n.ModifiedTimestamp
	m["labels"] = n.Labels
	m["body"] = n.Body
	m["spans"] = n.Spans
	m["items"] = n.Items
	m["images"] = n.Images
	m["files"] = n.Files
	m["audios"] = n.Audios
	reminders := make([]Reminder, len(n.Reminders))
	for i, r := range n.Reminders {
		if r.Repetition != nil && (r.Repetition.Occurrence == nil || r.Repetition.DayOfWeek == nil) {
			rep := *r.Repetition
			rep.Occurrence, rep.DayOfWeek = nil, nil
			r.Repetition = &rep
		}
		reminders[i] = r
	}
	m["reminders"] = reminders
	m["viewMode"] = n.ViewMode
	out, err := json.Marshal(m)
	if err != nil {
		return []byte("{}")
	}
	return out
}

// DecodeNote reads a note payload. Fields of the wrong type get their default value.
func DecodeNote(id string, data []byte) (Note, bool) {
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil || raw == nil {
		return Note{}, false
	}
	get := func(k string, v any) {
		if r, ok := raw[k]; ok && json.Unmarshal(r, v) != nil {
			if fixed, ok := integerNumbers(r); ok {
				_ = json.Unmarshal(fixed, v)
			}
		}
	}
	n := Note{ID: id}
	get("type", &n.Type)
	get("folder", &n.Folder)
	get("color", &n.Color)
	if !validColor(n.Color) {
		n.Color = ColorDefault // like Android
	}
	get("title", &n.Title)
	get("pinned", &n.Pinned)
	get("timestamp", &n.Timestamp)
	n.ModifiedTimestamp = n.Timestamp
	get("modifiedTimestamp", &n.ModifiedTimestamp)
	var labels []any
	get("labels", &labels)
	for _, l := range labels {
		if s, ok := l.(string); ok {
			n.Labels = append(n.Labels, s)
		}
	}
	get("body", &n.Body)

	var spans []struct {
		Start, End                                   *int
		Bold, Italic, Monospace, Strikethrough, Link bool
		LinkData                                     *string `json:"linkData"`
	}
	get("spans", &spans)
	for _, s := range spans {
		if s.Start != nil && s.End != nil {
			n.Spans = append(n.Spans, Span{Start: *s.Start, End: *s.End, Bold: s.Bold, Italic: s.Italic,
				Monospace: s.Monospace, Strikethrough: s.Strikethrough, Link: s.Link, LinkData: s.LinkData})
		}
	}
	get("items", &n.Items)

	var files []struct{ LocalName, Name, OriginalName, MimeType *string }
	file := func(key string) []FileAttachment {
		files = nil
		get(key, &files)
		var out []FileAttachment
		for _, f := range files {
			local := f.LocalName
			if local == nil {
				local = f.Name
			}
			if local == nil || !IsSafeFileName(*local) {
				continue
			}
			a := FileAttachment{LocalName: *local, OriginalName: path.Base(*local), MimeType: "application/octet-stream"}
			if f.OriginalName != nil {
				a.OriginalName = *f.OriginalName
			}
			if f.MimeType != nil {
				a.MimeType = *f.MimeType
			}
			out = append(out, a)
		}
		return out
	}
	n.Images = file("images")
	n.Files = file("files")

	var audios []Audio
	get("audios", &audios)
	for _, a := range audios {
		if IsSafeFileName(a.Name) {
			n.Audios = append(n.Audios, a)
		}
	}

	var reminders []struct {
		ID, DateTime *int64
		Repetition   *Repetition
	}
	get("reminders", &reminders)
	for _, r := range reminders {
		if r.ID == nil || r.DateTime == nil {
			continue
		}
		rem := Reminder{ID: *r.ID, DateTime: *r.DateTime}
		if rep := r.Repetition; rep != nil && validUnit(rep.Unit) {
			rep.Value = max(1, rep.Value)
			if rep.Occurrence == nil || rep.DayOfWeek == nil || !validOccurrence(*rep.Occurrence) ||
				*rep.DayOfWeek < 1 || *rep.DayOfWeek > 7 {
				rep.Occurrence, rep.DayOfWeek = nil, nil
			}
			rem.Repetition = rep
		}
		n.Reminders = append(n.Reminders, rem)
	}
	get("viewMode", &n.ViewMode)

	// A null is the same as a missing key (PROTOCOL.md §5): it is not kept.
	extra := map[string]json.RawMessage{}
	for k, v := range raw {
		if !noteKeys[k] && !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			extra[k] = v
		}
	}
	n.Extra, _ = json.Marshal(extra)
	n.normalize()
	return n, true
}

// integerNumbers replaces each number with a fraction or an exponent by its integer part, like
// NSNumber.intValue (macOS) and org.json getLong (Android). ok is false if nothing changed.
func integerNumbers(data []byte) ([]byte, bool) {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return nil, false
	}
	changed := false
	var walk func(any) any
	walk = func(v any) any {
		switch t := v.(type) {
		case json.Number:
			if !strings.ContainsAny(string(t), ".eE") {
				break
			}
			if f, err := strconv.ParseFloat(string(t), 64); err == nil && math.Abs(f) < 1<<63 {
				changed = true
				return json.Number(strconv.FormatInt(int64(f), 10))
			}
		case []any:
			for i := range t {
				t[i] = walk(t[i])
			}
		case map[string]any:
			for k := range t {
				t[k] = walk(t[k])
			}
		}
		return v
	}
	v = walk(v)
	if !changed {
		return nil, false
	}
	out, err := json.Marshal(v)
	return out, err == nil
}

func validUnit(u string) bool {
	switch u {
	case "MINUTES", "HOURS", "DAYS", "WEEKS", "MONTHS", "YEARS":
		return true
	}
	return false
}

func validOccurrence(o int) bool { return o == -1 || (o >= 1 && o <= 4) }

// validColor: DEFAULT, #RRGGBB or #AARRGGBB (PROTOCOL.md §5).
func validColor(c string) bool {
	if c == ColorDefault {
		return true
	}
	if (len(c) != 7 && len(c) != 9) || c[0] != '#' {
		return false
	}
	for _, r := range c[1:] {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return false
		}
	}
	return true
}

func EncodeLabel(l Label) []byte {
	out, _ := json.Marshal(map[string]any{"v": 1, "value": l.Value, "order": l.Order})
	return out
}

func DecodeLabel(id string, data []byte) (Label, bool) {
	var p struct {
		Value *string
		Order int
	}
	err := json.Unmarshal(data, &p)
	if err != nil {
		if fixed, ok := integerNumbers(data); ok {
			err = json.Unmarshal(fixed, &p)
		}
	}
	if err != nil || p.Value == nil {
		return Label{}, false
	}
	return Label{ID: id, Value: *p.Value, Order: p.Order}, true
}
