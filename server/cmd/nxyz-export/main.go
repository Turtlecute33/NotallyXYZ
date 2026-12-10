// Command nxyz-export downloads and decrypts all data of one sync account.
// It reads the sync key from standard input, so that the key does not appear in the
// shell history or the process list:
//
//	security find-generic-password -s notallyxyz-sync -w | nxyz-export -server https://notes.example.com -out ./export
//
// Output: notes/<id>.json (note payloads), labels.json, attachments/<name>.
package main

import (
	"bufio"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"notallyxyz-server/seal"
)

// The apps use the same limits. A page of changes has at most about 22 MiB of JSON.
const (
	maxJSONBytes = 64 << 20
	maxBlobBytes = 1 << 30
)

type change struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Data []byte `json:"data"`
}

func main() {
	server := flag.String("server", "", "server URL, e.g. https://notes.example.com")
	out := flag.String("out", "export", "output directory")
	flag.Parse()
	if *server == "" {
		fmt.Fprintln(os.Stderr, "usage: nxyz-export -server URL [-out DIR] < key")
		os.Exit(2)
	}
	if u, err := url.Parse(*server); err != nil || u.Host == "" ||
		u.Scheme != "https" && !(u.Scheme == "http" && loopback(u.Hostname())) {
		fail(errors.New("the server URL must start with https:// (http:// only for localhost)"))
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && err != io.EOF {
		fail(err)
	}
	key, err := seal.ParseKey(line)
	if err != nil {
		fail(fmt.Errorf("sync key: %w", err))
	}
	keys := seal.DeriveKeys(key)
	c := client{base: strings.TrimRight(*server, "/") + "/v1", token: base64.RawURLEncoding.EncodeToString(keys.AuthToken)}

	for _, dir := range []string{"notes", "attachments"} {
		if err := os.MkdirAll(filepath.Join(*out, dir), 0o700); err != nil {
			fail(err)
		}
	}
	// A change during the export can put a newer version of a record on a later page.
	// Keep only the newest version of each record.
	notes := map[string][]string{} // note id -> attachment names
	labels := map[string]json.RawMessage{}
	var labelIDs []string // in the order of the first version
	skipped, failed := 0, 0
	for since, more := uint64(0), true; more; {
		var page struct {
			Changes []change `json:"changes"`
			Seq     uint64   `json:"seq"`
			More    bool     `json:"more"`
		}
		if err := c.getJSON(fmt.Sprintf("/changes?since=%d&limit=1000", since), &page); err != nil {
			fail(err)
		}
		for _, ch := range page.Changes {
			// The server can send anything: the id becomes a file name, and only the
			// sealed data says if a change is a deletion.
			if !validID(ch.ID) || ch.Kind != "note" && ch.Kind != "label" {
				skipped++
				continue
			}
			plain, err := seal.Open(keys.EncKey, seal.AD(ch.Kind, ch.ID), ch.Data)
			if err != nil {
				skipped++
				continue
			}
			var p struct {
				Deleted bool   `json:"deleted"`
				Value   string `json:"value"`
			}
			jsonErr := json.Unmarshal(plain, &p)
			notePath := filepath.Join(*out, "notes", ch.ID+".json")
			if jsonErr == nil && p.Deleted {
				// Remove a version from an earlier page.
				if _, ok := notes[ch.ID]; ok && ch.Kind == "note" {
					if err := os.Remove(notePath); err != nil {
						fail(err)
					}
					delete(notes, ch.ID)
				}
				if ch.Kind == "label" {
					delete(labels, ch.ID)
				}
				continue
			}
			switch ch.Kind {
			case "note":
				if err := os.WriteFile(notePath, plain, 0o600); err != nil {
					fail(err)
				}
				notes[ch.ID] = attachmentNames(plain)
			case "label":
				// labels.json must stay valid JSON.
				if jsonErr != nil || seal.LabelID(keys.IDKey, p.Value) != ch.ID {
					skipped++
					continue
				}
				if _, ok := labels[ch.ID]; !ok {
					labelIDs = append(labelIDs, ch.ID)
				}
				labels[ch.ID] = plain
			}
		}
		if page.More && page.Seq <= since {
			fail(errors.New("the server sent more changes without a new cursor"))
		}
		since, more = page.Seq, page.More
	}
	labelList := []json.RawMessage{}
	for _, id := range labelIDs {
		if l, ok := labels[id]; ok {
			labelList = append(labelList, l)
		}
	}
	raw, err := json.MarshalIndent(labelList, "", "  ")
	if err != nil {
		fail(err)
	}
	if err := os.WriteFile(filepath.Join(*out, "labels.json"), raw, 0o600); err != nil {
		fail(err)
	}
	// Notes can share an attachment, for example a conflict copy: download it once.
	names := map[string]bool{}
	for _, list := range notes {
		for _, name := range list {
			names[name] = true
		}
	}
	files := 0
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if !safeName(name) {
			fmt.Fprintf(os.Stderr, "attachment %q: not a safe file name\n", name)
			failed++
			continue
		}
		id := seal.BlobID(keys.IDKey, name)
		sealed, err := c.get("/blobs/"+id, maxBlobBytes)
		if err != nil {
			fmt.Fprintf(os.Stderr, "attachment %s: %v\n", name, err)
			failed++
			continue
		}
		plain, err := seal.Open(keys.EncKey, seal.AD("blob", id), sealed)
		if err != nil {
			skipped++
			continue
		}
		if err := os.WriteFile(filepath.Join(*out, "attachments", name), plain, 0o600); err != nil {
			fail(err)
		}
		files++
	}
	fmt.Printf("%d notes, %d labels, %d attachments, %d records rejected (not decryptable or invalid)\n", len(notes), len(labelList), files, skipped)
	if skipped > 0 || failed > 0 {
		fail(fmt.Errorf("the export is not complete: %d records rejected, %d attachments failed", skipped, failed))
	}
}

func attachmentNames(note []byte) []string {
	var n struct {
		Images []struct{ LocalName string } `json:"images"`
		Files  []struct{ LocalName string } `json:"files"`
		Audios []struct{ Name string }      `json:"audios"`
	}
	if json.Unmarshal(note, &n) != nil {
		return nil
	}
	var names []string
	for _, f := range append(n.Images, n.Files...) {
		names = append(names, f.LocalName)
	}
	for _, a := range n.Audios {
		names = append(names, a.Name)
	}
	return names
}

func safeName(name string) bool {
	return name != "" && len(name) <= 255 && !strings.HasPrefix(name, ".") &&
		!strings.ContainsAny(name, "/\\") && !strings.ContainsFunc(name, unicode.IsControl)
}

func validID(id string) bool {
	_, err := hex.DecodeString(id)
	return err == nil && len(id) == 32 && strings.ToLower(id) == id
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

type client struct{ base, token string }

func (c client) get(path string, max int64) ([]byte, error) {
	req, _ := http.NewRequest("GET", c.base+path, nil)
	req.Header.Set("Authorization", "Bearer "+c.token)
	// No redirects: Go sends the token again to the same host, also over http.
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := (&http.Client{Timeout: 10 * time.Minute, CheckRedirect: noRedirect}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > max {
		return nil, errors.New("the response is too large")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

func (c client) getJSON(path string, v any) error {
	body, err := c.get(path, maxJSONBytes)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, v)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
