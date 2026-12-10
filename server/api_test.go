package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const invite = "test-invite-token-0123456789"

func newTestServer(t *testing.T, mutate func(*config)) *httptest.Server {
	t.Helper()
	dir := t.TempDir()
	cfg := config{dataDir: dir, signupToken: invite, maxBlobBytes: 1 << 20}
	if mutate != nil {
		mutate(&cfg)
	}
	store, err := openStore(filepath.Join(dir, "db"), filepath.Join(dir, "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(newAPI(cfg, store).routes())
	t.Cleanup(func() { srv.Close(); store.Close() })
	return srv
}

func newToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func do(t *testing.T, srv *httptest.Server, method, path, token string, body any) (int, map[string]any) {
	t.Helper()
	var r io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		r = bytes.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		r = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, srv.URL+path, r)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		out = map[string]any{"raw": string(raw)}
	}
	return resp.StatusCode, out
}

func signup(t *testing.T, srv *httptest.Server) string {
	tok := newToken()
	if code, _ := do(t, srv, "POST", "/v1/account", tok, map[string]string{"invite": invite}); code != 201 {
		t.Fatalf("signup: %d", code)
	}
	return tok
}

func TestAccount(t *testing.T) {
	srv := newTestServer(t, func(c *config) { c.maxAccounts = 1 })
	if code, _ := do(t, srv, "GET", "/v1/health", "", nil); code != 200 {
		t.Fatal("health")
	}
	tok := newToken()
	if code, _ := do(t, srv, "POST", "/v1/account", tok, map[string]string{"invite": "wrong-wrong-wrong-wrong"}); code != 403 {
		t.Fatalf("wrong invite: %d", code)
	}
	if code, _ := do(t, srv, "GET", "/v1/account", tok, nil); code != 401 {
		t.Fatalf("unknown token: %d", code)
	}
	if code, _ := do(t, srv, "POST", "/v1/account", tok, map[string]string{"invite": invite}); code != 201 {
		t.Fatalf("create: %d", code)
	}
	if code, _ := do(t, srv, "POST", "/v1/account", tok, map[string]string{"invite": ""}); code != 200 {
		t.Fatalf("exists: %d", code)
	}
	if code, body := do(t, srv, "POST", "/v1/account", newToken(), map[string]string{"invite": strings.Repeat("x", 100<<10)}); code != 413 || body["error"] != "too_large" {
		t.Fatalf("large body: %d %v", code, body)
	}
	if code, body := do(t, srv, "POST", "/v1/account", newToken(), map[string]string{"invite": invite}); code != 403 || body["error"] != "accounts_limit" {
		t.Fatalf("limit: %d %v", code, body)
	}
	code, info := do(t, srv, "GET", "/v1/account", tok, nil)
	if code != 200 || info["seq"].(float64) != 0 || info["maxBlobBytes"].(float64) != 1<<20 {
		t.Fatalf("info: %d %v", code, info)
	}
	if code, _ := do(t, srv, "DELETE", "/v1/account", tok, nil); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if code, _ := do(t, srv, "GET", "/v1/account", tok, nil); code != 401 {
		t.Fatalf("after delete: %d", code)
	}
}

func TestSignupDisabled(t *testing.T) {
	srv := newTestServer(t, func(c *config) { c.signupToken = "" })
	code, body := do(t, srv, "POST", "/v1/account", newToken(), map[string]string{"invite": ""})
	if code != 403 || body["error"] != "signup_disabled" {
		t.Fatalf("%d %v", code, body)
	}
}

func TestRateLimit(t *testing.T) {
	srv := newTestServer(t, nil)
	var code int
	for i := 0; i < 31; i++ {
		code, _ = do(t, srv, "GET", "/v1/account", newToken(), nil)
	}
	if code != 429 {
		t.Fatalf("want 429, got %d", code)
	}
}

const idA = "0123456789abcdef0123456789abcdef"
const idB = "fedcba9876543210fedcba9876543210"

func changesOf(body map[string]any) []map[string]any {
	var out []map[string]any
	for _, c := range body["changes"].([]any) {
		out = append(out, c.(map[string]any))
	}
	return out
}

func TestChanges(t *testing.T) {
	srv := newTestServer(t, nil)
	tok := signup(t, srv)
	push := func(changes ...map[string]any) []any {
		code, body := do(t, srv, "POST", "/v1/changes", tok, map[string]any{"changes": changes})
		if code != 200 {
			t.Fatalf("push: %d %v", code, body)
		}
		return body["results"].([]any)
	}
	data := []byte("ciphertext")
	res := push(map[string]any{"kind": "note", "id": idA, "base": 0, "data": data},
		map[string]any{"kind": "label", "id": idB, "base": 0, "data": data})
	if res[0].(map[string]any)["seq"].(float64) != 1 || res[1].(map[string]any)["seq"].(float64) != 2 {
		t.Fatalf("seqs: %v", res)
	}
	// Stale base is a conflict and is not written.
	res = push(map[string]any{"kind": "note", "id": idA, "base": 0, "data": []byte("other")})
	if r := res[0].(map[string]any); r["conflict"] != true || r["seq"].(float64) != 1 {
		t.Fatalf("conflict: %v", res)
	}
	// A tombstone carries sealed data; the server keeps it and returns it.
	res = push(map[string]any{"kind": "note", "id": idA, "base": 1, "deleted": true, "data": []byte("sealed tombstone")})
	if res[0].(map[string]any)["seq"].(float64) != 3 {
		t.Fatalf("delete: %v", res)
	}
	_, body := do(t, srv, "GET", "/v1/changes?since=0", tok, nil)
	ch := changesOf(body)
	if len(ch) != 2 || ch[1]["deleted"] != false || ch[0]["id"] != idB || ch[1]["id"] != idA || body["seq"].(float64) != 3 {
		t.Fatalf("pull: %v", body)
	}
	if got, _ := base64.StdEncoding.DecodeString(ch[0]["data"].(string)); string(got) != "ciphertext" {
		t.Fatal("data mismatch")
	}
	if got, _ := base64.StdEncoding.DecodeString(ch[1]["data"].(string)); string(got) != "sealed tombstone" {
		t.Fatalf("tombstone data: %v", ch[1])
	}
	_, info := do(t, srv, "GET", "/v1/account", tok, nil)
	if info["bytes"].(float64) != float64(len("ciphertext")+len("sealed tombstone")) {
		t.Fatalf("bytes with tombstone: %v", info)
	}
	_, body = do(t, srv, "GET", "/v1/changes?since=2&limit=1", tok, nil)
	if ch := changesOf(body); len(ch) != 1 || body["more"] != false {
		t.Fatalf("page: %v", body)
	}
	_, body = do(t, srv, "GET", "/v1/changes?since=0&limit=1", tok, nil)
	if body["more"] != true || body["seq"].(float64) != 2 {
		t.Fatalf("more: %v", body)
	}
	// Invalid input.
	for _, bad := range []map[string]any{
		{"kind": "note", "id": "XYZ", "base": 0, "data": data},
		{"kind": "evil", "id": idA, "base": 0, "data": data},
		{"kind": "note", "id": idA, "base": 0},
		{"kind": "note", "id": idA, "base": 3, "deleted": true}, // tombstone without sealed data
	} {
		if code, _ := do(t, srv, "POST", "/v1/changes", tok, map[string]any{"changes": []any{bad}}); code != 400 {
			t.Fatalf("bad %v: %d", bad, code)
		}
	}
	// Accounts are isolated.
	other := signup(t, srv)
	if _, body := do(t, srv, "GET", "/v1/changes", other, nil); len(changesOf(body)) != 0 {
		t.Fatal("leak between accounts")
	}
}

// A body of many small elements must stop at the element limit, so that the memory does not
// grow with the number of elements. Before, a 32 MiB {"changes":[{},{},...]} used about 900 MiB.
func TestTooManyElements(t *testing.T) {
	srv := newTestServer(t, nil)
	tok := signup(t, srv)
	for _, c := range []struct {
		path, field, elem string
		n                 int
	}{
		{"/v1/changes", "changes", `{}`, 1 << 20},
		{"/v1/blobs/missing", "ids", `""`, 4 << 20},
	} {
		body := []byte(`{"` + c.field + `":[` + strings.Repeat(c.elem+",", c.n-1) + c.elem + `]}`)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		code, resp := do(t, srv, "POST", c.path, tok, body)
		runtime.ReadMemStats(&after)
		if code != 400 || resp["error"] != "bad_request" {
			t.Fatalf("%s: %d %v", c.path, code, resp)
		}
		if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 100<<20 {
			t.Errorf("%s: %d MiB allocated for a body of %d MiB", c.path, alloc>>20, len(body)>>20)
		}
	}
	// The limits themselves do not change.
	ids := make([]string, 10000)
	for i := range ids {
		ids[i] = idA
	}
	if code, _ := do(t, srv, "POST", "/v1/blobs/missing", tok, map[string]any{"ids": ids}); code != 200 {
		t.Fatalf("10000 ids: %d", code)
	}
	if code, _ := do(t, srv, "POST", "/v1/blobs/missing", tok, map[string]any{"ids": append(ids, idA)}); code != 400 {
		t.Fatalf("10001 ids: %d", code)
	}
	changes := make([]map[string]any, 1001)
	for i := range changes {
		changes[i] = map[string]any{"kind": "note", "id": fmt.Sprintf("%032x", i), "base": 0, "data": []byte("x")}
	}
	if code, _ := do(t, srv, "POST", "/v1/changes", tok, map[string]any{"changes": changes}); code != 400 {
		t.Fatalf("1001 changes: %d", code)
	}
	if code, _ := do(t, srv, "POST", "/v1/changes", tok, map[string]any{"changes": changes[:1000]}); code != 200 {
		t.Fatalf("1000 changes: %d", code)
	}
}

func TestLongPoll(t *testing.T) {
	srv := newTestServer(t, nil)
	tok := signup(t, srv)
	done := make(chan map[string]any)
	go func() {
		_, body := do(t, srv, "GET", "/v1/changes?since=0&wait=10", tok, nil)
		done <- body
	}()
	time.Sleep(200 * time.Millisecond)
	do(t, srv, "POST", "/v1/changes", tok, map[string]any{"changes": []any{
		map[string]any{"kind": "note", "id": idA, "base": 0, "data": []byte("x")}}})
	select {
	case body := <-done:
		if len(changesOf(body)) != 1 {
			t.Fatalf("long poll: %v", body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("long poll not woken")
	}
}

func TestBlobs(t *testing.T) {
	srv := newTestServer(t, func(c *config) { c.maxAccountBytes = 3000 })
	tok := signup(t, srv)
	blob := bytes.Repeat([]byte{7}, 1000)
	_, body := do(t, srv, "POST", "/v1/blobs/missing", tok, map[string]any{"ids": []string{idA, idB}})
	if len(body["missing"].([]any)) != 2 {
		t.Fatalf("missing: %v", body)
	}
	if code, _ := do(t, srv, "PUT", "/v1/blobs/"+idA, tok, blob); code != 204 {
		t.Fatalf("put: %d", code)
	}
	if code, _ := do(t, srv, "PUT", "/v1/blobs/"+idA, tok, []byte("ignored")); code != 204 {
		t.Fatalf("put again: %d", code)
	}
	req, _ := http.NewRequest("GET", srv.URL+"/v1/blobs/"+idA, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Equal(got, blob) {
		t.Fatal("blob mismatch")
	}
	_, body = do(t, srv, "POST", "/v1/blobs/missing", tok, map[string]any{"ids": []string{idA, idB}})
	if m := body["missing"].([]any); len(m) != 1 || m[0] != idB {
		t.Fatalf("missing after put: %v", body)
	}
	if code, body := do(t, srv, "PUT", "/v1/blobs/"+idB, tok, bytes.Repeat([]byte{1}, 2500)); code != 507 {
		t.Fatalf("quota: %d %v", code, body)
	}
	_, body = do(t, srv, "GET", "/v1/blobs", tok, nil)
	if l := body["blobs"].([]any); len(l) != 1 || l[0].(map[string]any)["size"].(float64) != 1000 {
		t.Fatalf("list: %v", body)
	}
	if code, _ := do(t, srv, "DELETE", "/v1/blobs/"+idA, tok, nil); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if code, _ := do(t, srv, "GET", "/v1/blobs/"+idA, tok, nil); code != 404 {
		t.Fatalf("get deleted: %d", code)
	}
	_, info := do(t, srv, "GET", "/v1/account", tok, nil)
	if info["bytes"].(float64) != 0 {
		t.Fatalf("bytes after delete: %v", info)
	}
	other := signup(t, srv)
	do(t, srv, "PUT", "/v1/blobs/"+idB, tok, blob)
	if code, _ := do(t, srv, "GET", "/v1/blobs/"+idB, other, nil); code != 404 {
		t.Fatal("blob visible to other account")
	}
	if code, _ := do(t, srv, "PUT", "/v1/blobs/"+strings.Repeat("0", 31)+"Z", tok, blob); code != 400 {
		t.Fatal("bad blob id accepted")
	}
	if code, _ := do(t, srv, "PUT", "/v1/blobs/"+idA, tok, bytes.Repeat([]byte{1}, 2<<20)); code != 413 {
		t.Fatal("too large blob accepted")
	}
	if code, _ := do(t, srv, "PUT", "/v1/blobs/"+idA, tok, []byte{}); code != 400 {
		t.Fatalf("empty blob: %d", code)
	}
}

func TestBlobFileMissing(t *testing.T) {
	var dir string
	srv := newTestServer(t, func(c *config) { dir = c.dataDir })
	tok := signup(t, srv)
	do(t, srv, "PUT", "/v1/blobs/"+idA, tok, []byte("sealed"))
	files, _ := filepath.Glob(filepath.Join(dir, "blobs", "*", idA))
	if len(files) != 1 || os.Remove(files[0]) != nil {
		t.Fatalf("blob file: %v", files)
	}
	if code, _ := do(t, srv, "GET", "/v1/blobs/"+idA, tok, nil); code != 404 {
		t.Fatalf("get blob with no file: %d", code)
	}
	// The entry of the lost file is gone, so that the clients upload the blob again.
	_, body := do(t, srv, "POST", "/v1/blobs/missing", tok, map[string]any{"ids": []string{idA}})
	_, info := do(t, srv, "GET", "/v1/account", tok, nil)
	if len(body["missing"].([]any)) != 1 || info["bytes"].(float64) != 0 {
		t.Fatalf("after lost file: %v %v", body, info)
	}
	do(t, srv, "PUT", "/v1/blobs/"+idA, tok, []byte("sealed"))
	if _, body := do(t, srv, "GET", "/v1/blobs/"+idA, tok, nil); body["raw"] != "sealed" {
		t.Fatalf("upload again: %v", body)
	}
}

func TestCursorAhead(t *testing.T) {
	srv := newTestServer(t, nil)
	tok := signup(t, srv)
	do(t, srv, "POST", "/v1/changes", tok, map[string]any{"changes": []any{
		map[string]any{"kind": "note", "id": idA, "base": 0, "data": []byte("x")}}})
	if code, _ := do(t, srv, "GET", "/v1/changes?since=1&wait=1", tok, nil); code != 200 {
		t.Fatalf("since = seq: %d", code)
	}
	// For example after a restore of an old backup: the client must not skip changes.
	if code, body := do(t, srv, "GET", "/v1/changes?since=2&wait=10", tok, nil); code != 409 || body["error"] != "cursor_ahead" {
		t.Fatalf("since > seq: %d %v", code, body)
	}
}

func TestQuotaAllowsShrink(t *testing.T) {
	dir := t.TempDir()
	s, err := openStore(filepath.Join(dir, "db"), filepath.Join(dir, "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.CreateAccount(make([]byte, 32), 0)
	acct, _ := s.Lookup(make([]byte, 32))
	put := func(base uint64, size int, quota int64) error {
		_, err := s.Apply(acct, []ChangeIn{{Kind: "note", ID: idA, Base: base, Data: make([]byte, size)}}, quota)
		return err
	}
	// 100 bytes without a quota, then over a quota of 50: shrinking passes, growing does not.
	if err := put(0, 100, 0); err != nil {
		t.Fatal(err)
	}
	if err := put(1, 60, 50); err != nil {
		t.Fatalf("shrink over quota: %v", err)
	}
	if err := put(2, 70, 50); err != errQuota {
		t.Fatalf("grow over quota: %v", err)
	}
}

func TestNoAuthNotCounted(t *testing.T) {
	srv := newTestServer(t, nil)
	for i := 0; i < 40; i++ {
		if code, _ := do(t, srv, "GET", "/v1/account", "", nil); code != 401 {
			t.Fatalf("no auth: %d", code)
		}
		do(t, srv, "POST", "/v1/account", "", map[string]string{"invite": "wrong"})
	}
	if code, _ := do(t, srv, "GET", "/v1/account", signup(t, srv), nil); code != 200 {
		t.Fatalf("blocked by requests without auth: %d", code)
	}
}

func TestClientIP(t *testing.T) {
	a := &api{cfg: config{trustProxy: true}}
	for _, c := range []struct {
		remote string
		xff    []string
		want   string
	}{
		{"192.0.2.1:5", nil, "192.0.2.1"},
		{"[::ffff:192.0.2.1]:5", nil, "192.0.2.1"},
		{"[2001:db8:1:2:3:4:5:6]:5", nil, "2001:db8:1:2::/64"},
		{"10.0.0.1:5", []string{"198.51.100.1, 198.51.100.2", "spoofed, 203.0.113.9"}, "203.0.113.9"},
		// Some proxies add the port. A value that is not an address is not used.
		{"10.0.0.1:5", []string{"203.0.113.9:443"}, "203.0.113.9"},
		{"10.0.0.1:5", []string{"[2001:db8:1:2:3:4:5:6]:443"}, "2001:db8:1:2::/64"},
		{"10.0.0.1:5", []string{""}, "10.0.0.1"},
		{"10.0.0.1:5", []string{strings.Repeat("x", 100)}, "10.0.0.1"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		for _, v := range c.xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		if got := a.clientIP(r); got != c.want {
			t.Errorf("%s %v: %s, want %s", c.remote, c.xff, got, c.want)
		}
	}
}

func TestUploadTempSweep(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, "blobs", "acct", ".upload-x")
	if err := os.MkdirAll(filepath.Dir(tmp), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("part"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := openStore(filepath.Join(dir, "db"), filepath.Join(dir, "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatalf("temp file not removed: %v", err)
	}
}

// A DELETE /v1/account that authenticated before an earlier DELETE ended must not delete
// the new account that the same token created in between.
func TestStaleAccountDelete(t *testing.T) {
	dir := t.TempDir()
	s, err := openStore(filepath.Join(dir, "db"), filepath.Join(dir, "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	hash := make([]byte, 32)
	s.CreateAccount(hash, 0)
	old, _ := s.Lookup(hash)
	if err := s.DeleteAccount(hash, old); err != nil {
		t.Fatal(err)
	}
	s.CreateAccount(hash, 0)
	acct, _ := s.Lookup(hash)
	if err := s.DeleteAccount(hash, old); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.Lookup(hash); !ok || got != acct {
		t.Fatalf("the new account was deleted: %q %v", got, ok)
	}
	if _, err := s.Info(acct); err != nil {
		t.Fatal(err)
	}
}

// GET repairs a lost blob file, but a DELETE and a new PUT of the same id can run between its
// failed open and the repair. Then the repair must keep the new blob.
func TestLostBlobRepairKeepsNewUpload(t *testing.T) {
	dir := t.TempDir()
	s, err := openStore(filepath.Join(dir, "db"), filepath.Join(dir, "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.CreateAccount(make([]byte, 32), 0)
	acct, _ := s.Lookup(make([]byte, 32))
	if err := s.PutBlob(acct, idA, 6, strings.NewReader("sealed"), 0); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteLostBlob(acct, idA); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.blobPath(acct, idA)); err != nil || !s.BlobExists(acct, idA) {
		t.Fatalf("repair deleted a stored blob: %v", err)
	}
	if err := os.Remove(s.blobPath(acct, idA)); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteLostBlob(acct, idA); err != nil || s.BlobExists(acct, idA) {
		t.Fatalf("entry of a lost file kept: %v", err)
	}
}

func newTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := openStore(filepath.Join(dir, "db"), filepath.Join(dir, "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.CreateAccount(make([]byte, 32), 0)
	acct, _ := s.Lookup(make([]byte, 32))
	return s, acct
}

// A batch whose body arrives after the write timeout still gets its response. Before, the
// server stored the changes, but the write deadline had ended, so the client got no results.
func TestSlowChangesBody(t *testing.T) {
	dir := t.TempDir()
	store, err := openStore(filepath.Join(dir, "db"), filepath.Join(dir, "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(newAPI(config{dataDir: dir, signupToken: invite}, store).routes())
	srv.Config.ReadTimeout = 300 * time.Millisecond
	srv.Config.WriteTimeout = 300 * time.Millisecond
	srv.Start()
	t.Cleanup(func() { srv.Close(); store.Close() })
	tok := signup(t, srv)
	pr, pw := io.Pipe()
	go func() {
		pw.Write([]byte(`{"changes":[`))
		time.Sleep(600 * time.Millisecond)
		pw.Write([]byte(`{"kind":"note","id":"` + idA + `","base":0,"data":"eA=="}]}`))
		pw.Close()
	}()
	req, _ := http.NewRequest("POST", srv.URL+"/v1/changes", pr)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("no response: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

// A body over the limit gets 413 from its Content-Length, before the server reads it.
func TestChangesTooLarge(t *testing.T) {
	srv := newTestServer(t, nil)
	tok := signup(t, srv)
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(conn, "POST /v1/changes HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n\r\n", tok, maxRequestBytes+1)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 413 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

// A page has at most maxBytes of data, or one larger record. Before, the check came before
// the next record, so a page could have almost twice the limit.
func TestChangesPageBytes(t *testing.T) {
	s, acct := newTestStore(t)
	if _, err := s.Apply(acct, []ChangeIn{{Kind: "note", ID: idA, Data: make([]byte, 60)},
		{Kind: "note", ID: idB, Data: make([]byte, 60)}}, 0); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		since    uint64
		maxBytes int
		n        int
		last     uint64
		more     bool
	}{
		{0, 100, 1, 1, true},
		{0, 50, 1, 1, true}, // a record larger than the limit comes alone
		{0, 120, 2, 2, false},
		{1, 100, 1, 2, false},
	} {
		ch, last, more, err := s.Changes(acct, c.since, 10, c.maxBytes)
		if err != nil || len(ch) != c.n || last != c.last || more != c.more {
			t.Errorf("since %d, max %d: %d changes, seq %d, more %v, %v", c.since, c.maxBytes, len(ch), last, more, err)
		}
	}
}

// A Content-Length close to the int64 maximum must not overflow the quota check. Before, the
// sum became negative and passed, so the upload was written to the disk without a limit.
func TestBlobQuotaOverflow(t *testing.T) {
	s, acct := newTestStore(t)
	if err := s.PutBlob(acct, idA, 6, strings.NewReader("sealed"), 1000); err != nil {
		t.Fatal(err)
	}
	if err := s.PutBlob(acct, idB, math.MaxInt64-1, strings.NewReader("x"), 1000); err != errQuota {
		t.Fatalf("huge size: %v", err)
	}
}

// Uploads in progress count against the quota, so that parallel uploads cannot write more
// than the quota to the disk.
func TestBlobQuotaParallel(t *testing.T) {
	s, acct := newTestStore(t)
	pr, pw := io.Pipe()
	done := make(chan error)
	go func() { done <- s.PutBlob(acct, idA, 600, pr, 1000) }()
	pw.Write(make([]byte, 1)) // returns when the upload reads, after its quota check
	if err := s.PutBlob(acct, idB, 600, bytes.NewReader(make([]byte, 600)), 1000); err != errQuota {
		t.Fatalf("second upload: %v", err)
	}
	pw.Write(make([]byte, 599))
	pw.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := s.PutBlob(acct, idB, 400, bytes.NewReader(make([]byte, 400)), 1000); err != nil {
		t.Fatalf("upload within the quota: %v", err)
	}
	if err := s.PutBlob(acct, "00000000000000000000000000000000", 1, strings.NewReader("x"), 1000); err != errQuota {
		t.Fatalf("upload over the quota: %v", err)
	}
}

// A client that sends less than it announced gets 400, and the server logs nothing: the error
// of a broken connection can hold the client address, and logs must not have addresses.
func TestBlobUploadBroken(t *testing.T) {
	srv := newTestServer(t, nil)
	tok := signup(t, srv)
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "PUT /v1/blobs/%s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: 100\r\n\r\nshort", idA, tok)
	conn.(*net.TCPConn).CloseWrite()
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 || logs.Len() != 0 {
		t.Fatalf("status %d, log %q", resp.StatusCode, logs.String())
	}
	if code, _ := do(t, srv, "GET", "/v1/blobs/"+idA, tok, nil); code != 404 {
		t.Fatalf("incomplete blob stored: %d", code)
	}
}
