package panel

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestEmptyFileDirectory(t *testing.T) {
	local, remote := net.Pipe()
	defer local.Close()
	defer remote.Close()
	go func() {
		s := bufio.NewScanner(remote)
		for s.Scan() {
			fmt.Fprint(remote, "error id=1281 msg=database\\sempty\\sresult\\sset\n")
		}
	}()
	c := queryClient{conn: local, scanner: bufio.NewScanner(local)}
	for _, name := range []string{"ftgetfilelist", "complainlist", "tokenlist", "servertemppasswordlist", "banlist"} {
		rows, err := c.run(context.Background(), name, nil, nil)
		if err != nil || rows == nil || len(rows) != 0 {
			t.Fatalf("empty list %s: %v %v", name, rows, err)
		}
	}
	if _, err := c.run(context.Background(), "ftgetfileinfo", nil, nil); err == nil {
		t.Fatal("missing file error was hidden")
	}
}

func TestChannelFileStreaming(t *testing.T) {
	c, _, e := LoadConfig(filepath.Join(t.TempDir(), "config.yaml"))
	if e != nil {
		t.Fatal(e)
	}
	a, e := NewApp(c, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer listener.Close()
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	type job struct {
		name, direction string
		size            int64
		data            []byte
	}
	jobs := map[string]job{}
	files := map[string][]byte{}
	var mu sync.Mutex
	var active, initializations, stops atomic.Int64
	go func() {
		for {
			conn, e := listener.Accept()
			if e != nil {
				return
			}
			active.Add(1)
			go func() {
				defer active.Add(-1)
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
				key := make([]byte, 32)
				if _, e := io.ReadFull(conn, key); e != nil {
					return
				}
				mu.Lock()
				j, ok := jobs[string(key)]
				delete(jobs, string(key))
				mu.Unlock()
				if !ok {
					return
				}
				if j.direction == "upload" {
					data, e := io.ReadAll(io.LimitReader(conn, j.size))
					mu.Lock()
					files[j.name] = data
					mu.Unlock()
					if e != nil || int64(len(data)) != j.size {
						return
					}
					return
				}
				if j.name == "/stall" {
					_, _ = conn.Write(make([]byte, 32<<10))
					var b [1]byte
					_, _ = conn.Read(b[:])
					return
				}
				_, _ = conn.Write(j.data)
			}()
		}
	}()
	address := fakeQuery(t, func(cmd string, params map[string]string) (string, bool) {
		switch cmd {
		case "ftinitupload", "ftinitdownload":
			initializations.Add(1)
			if params["cid"] != "1" {
				t.Error("cross-channel initialization")
			}
			key := rand.Text() + "abcdef"
			j := job{name: params["name"]}
			mu.Lock()
			defer mu.Unlock()
			if cmd == "ftinitupload" && files[j.name] != nil {
				return "clientftfid=1 status=2051 msg=file\\salready\\sexists\n\r", true
			}
			if cmd == "ftinitupload" {
				if params["overwrite"] != "0" || params["resume"] != "0" {
					t.Error("unexpected overwrite or resume")
				}
				j.direction = "upload"
				j.size, _ = strconv.ParseInt(params["size"], 10, 64)
			} else {
				j.direction = "download"
				j.data = files[j.name]
				j.size = int64(len(j.data))
				if j.name == "/stall" {
					j.size = 16 << 20
				}
			}
			jobs[key] = j
			return fmt.Sprintf("clientftfid=%s serverftfid=1 ftkey=%s port=%s seekpos=0 size=%d\n\r", params["clientftfid"], key, port, j.size), true
		case "ftgetfilelist":
			return "name=existing.bin type=1 size=1\n\r", true
		case "ftgetfileinfo":
			mu.Lock()
			size := len(files[params["name"]])
			mu.Unlock()
			return fmt.Sprintf("name=file size=%d\n\r", size), true
		case "ftstop":
			stops.Add(1)
			return "", true
		case "ftrenamefile":
			if params["tcid"] == "2" {
				t.Error("out-of-scope file move reached TS")
			}
			return "", true
		}
		return "", false
	})
	if _, e = a.Store.DB.Exec("INSERT INTO servers VALUES('local','Local',?,'127.0.0.1:9987',1,'','')", address); e != nil {
		t.Fatal(e)
	}
	if _, e = a.Store.DB.Exec(`UPDATE roles SET capabilities='["files.read","files.manage"]' WHERE id='owner'`); e != nil {
		t.Fatal(e)
	}
	if _, e = a.Store.DB.Exec("UPDATE bindings SET server_id='local',channel_id=1 WHERE user_id='owner'"); e != nil {
		t.Fatal(e)
	}
	out := httptest.NewRecorder()
	p, e := a.newSession(out, httptest.NewRequest("GET", "/", nil), User{ID: "owner", Username: c.Admin.Username})
	if e != nil {
		t.Fatal(e)
	}
	cookie := out.Result().Cookies()[0]
	server := httptest.NewUnstartedServer(a)
	server.Config.ReadTimeout = 100 * time.Millisecond
	server.Start()
	defer server.Close()
	request := func(method, path string, body io.Reader, form bool) *http.Request {
		r, e := http.NewRequest(method, server.URL+"/api/servers/local/"+path, body)
		if e != nil {
			t.Fatal(e)
		}
		r.AddCookie(cookie)
		r.Header.Set("Origin", server.URL)
		if form {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			r.Header.Set("X-CSRF-Token", p.CSRF)
			r.Header.Set("Content-Type", "application/octet-stream")
		}
		return r
	}
	send := func(r *http.Request, want int) []byte {
		t.Helper()
		res, e := server.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		data, e := io.ReadAll(res.Body)
		if e != nil {
			t.Fatal(e)
		}
		if res.StatusCode != want {
			t.Fatalf("%s got %d want %d %s", r.URL.Path, res.StatusCode, want, data)
		}
		return data
	}
	for _, channel := range []string{"2", "0"} {
		send(request("POST", "files/upload?cid="+channel+"&name=/x", strings.NewReader("x"), false), 403)
	}
	send(request("POST", "files/upload?cid=1&name=/../x", strings.NewReader("x"), false), 400)
	bad := url.Values{"cid": {"1"}, "name": {"/x"}, "csrf": {"wrong"}}
	send(request("POST", "files/download", strings.NewReader(bad.Encode()), true), 403)
	if initializations.Load() != 0 {
		t.Fatal("denied requests initialized transfers")
	}
	payload := bytes.Repeat([]byte("streaming-content\x00\xff"), 8192)
	send(request("POST", "files/upload?cid=1&name="+url.QueryEscape("/音乐.bin"), bytes.NewReader(payload), false), 200)
	send(request("POST", "files/upload?cid=1&name="+url.QueryEscape("/音乐.bin"), strings.NewReader("overwrite"), false), 409)
	form := url.Values{"cid": {"1"}, "name": {"/音乐.bin"}, "csrf": {p.CSRF}}
	if data := send(request("POST", "files/download", strings.NewReader(form.Encode()), true), 200); !bytes.Equal(data, payload) {
		t.Fatal("streamed bytes differ")
	}
	// A valid upload can outlive the server's ordinary request read timeout.
	slowBody, slowWriter := io.Pipe()
	slowRequest := request("POST", "files/upload?cid=1&name=/slow-valid", slowBody, false)
	slowRequest.ContentLength = 64 << 10
	go func() {
		defer slowWriter.Close()
		for range 2 {
			time.Sleep(150 * time.Millisecond)
			_, _ = slowWriter.Write(make([]byte, 32<<10))
		}
	}()
	send(slowRequest, 200)
	// A partial upload must release the slot and ask TS to stop its owned transfer.
	pipe, writer := io.Pipe()
	r := request("POST", "files/upload?cid=1&name=/partial", pipe, false)
	r.ContentLength = 128 << 10
	go func() {
		_, _ = writer.Write(make([]byte, 32<<10))
		time.Sleep(100 * time.Millisecond)
		_ = writer.CloseWithError(io.ErrUnexpectedEOF)
	}()
	if response, _ := server.Client().Do(r); response != nil {
		response.Body.Close()
	}
	deadline := time.Now().Add(7 * time.Second)
	for len(a.fileSlots) != 4 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(a.fileSlots) != 4 || stops.Load() == 0 {
		t.Fatal("canceled upload retained resources")
	}
	// Bounded concurrency rejects excess work before another Query initialization.
	var reserved []uint16
	for range 4 {
		reserved = append(reserved, <-a.fileSlots)
	}
	before := initializations.Load()
	send(request("POST", "files/upload?cid=1&name=/busy", strings.NewReader("x"), false), 429)
	if initializations.Load() != before {
		t.Fatal("busy upload initialized TS transfer")
	}
	for _, id := range reserved {
		a.fileSlots <- id
	}
	data, _ := json.Marshal(map[string]any{"params": map[string]string{"cid": "1", "tcid": "2", "oldname": "/x", "newname": "/y"}})
	move := request("POST", "commands/ftrenamefile", bytes.NewReader(data), false)
	move.Header.Set("Content-Type", "application/json")
	send(move, 403)
	collision, _ := json.Marshal(map[string]any{"params": map[string]string{"cid": "1", "oldname": "/x", "newname": "/existing.bin"}})
	conflict := request("POST", "commands/ftrenamefile", bytes.NewReader(collision), false)
	conflict.Header.Set("Content-Type", "application/json")
	send(conflict, 409)
	// Revoke access while a real HTTP download is waiting on its TCP source.
	form.Set("name", "/stall")
	res, e := server.Client().Do(request("POST", "files/download", strings.NewReader(form.Encode()), true))
	if e != nil {
		t.Fatal(e)
	}
	defer res.Body.Close()
	if _, e = io.ReadFull(res.Body, make([]byte, 32<<10)); e != nil {
		t.Fatal(e)
	}
	if _, e = a.Store.DB.Exec("UPDATE bindings SET channel_id=2 WHERE user_id='owner'"); e != nil {
		t.Fatal(e)
	}
	started := time.Now()
	_, e = io.Copy(io.Discard, res.Body)
	if e == nil || time.Since(started) > 7*time.Second {
		t.Fatal("revoked stream did not close", e, time.Since(started))
	}
	deadline = time.Now().Add(7 * time.Second)
	for (len(a.fileSlots) != 4 || active.Load() != 0) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(a.fileSlots) != 4 || active.Load() != 0 {
		t.Fatal("transfer slots or TCP handlers retained")
	}
	t.Logf("upload/download %d bytes identical; cancel, four-slot bound, cross-channel denial and revoke in %s passed", len(payload), time.Since(started).Round(time.Millisecond))
}
