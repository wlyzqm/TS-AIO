package panel

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTSIdentityLoginConnectionProof(t *testing.T) {
	messages := make(chan string, 4)
	var departed atomic.Bool
	var subscribed atomic.Bool
	address := fakeQuery(t, func(name string, params map[string]string) (string, bool) {
		switch name {
		case "clientlist":
			return "clid=7 client_type=0 client_nickname=Listener client_unique_identifier=testUID\n\r", true
		case "servernotifyregister":
			subscribed.Store(params["event"] == "server")
			return "", true
		case "clientinfo":
			prefix := ""
			if departed.Swap(false) {
				prefix = "notifyclientleftview cfid=1 ctid=0 reasonid=8 clid=7\n\r"
			}
			return prefix + "client_unique_identifier=testUID client_nickname=Listener\n\r", true
		case "sendtextmessage":
			if params["targetmode"] != "1" || params["target"] != "7" {
				return "", false
			}
			messages <- params["msg"]
			return "", true
		}
		return "", false
	})
	c, _, err := LoadConfig(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewApp(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	_, err = a.Store.DB.Exec("INSERT INTO servers VALUES('ts','Local',?,'127.0.0.1:9987',1,'',''); INSERT INTO ts_login_servers VALUES('ts')", address)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(a)
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	post := func(path string, value any) (int, []byte) {
		t.Helper()
		body, _ := json.Marshal(value)
		r, e := client.Post(server.URL+path, "application/json", strings.NewReader(string(body)))
		if e != nil {
			t.Fatal(e)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, b
	}
	start := func() (string, string) {
		t.Helper()
		status, b := post("/api/auth/teamspeak/start", map[string]string{"server_id": "ts", "uid": "testUID"})
		if status != 200 {
			t.Fatalf("start %d %s", status, b)
		}
		var result map[string]string
		_ = json.Unmarshal(b, &result)
		code := regexp.MustCompile(`[0-9]{8}`).FindString(<-messages)
		if code == "" || !subscribed.Load() {
			t.Fatal("missing private code or event subscription")
		}
		if strings.Contains(string(b), code) {
			t.Fatal("code exposed to initiating browser")
		}
		return result["challenge_id"], code
	}
	verify := func(id, code string) (int, []byte) {
		return post("/api/auth/teamspeak/verify", map[string]string{"challenge_id": id, "code": code})
	}
	id, code := start()
	wrong := "00000000"
	if wrong == code {
		wrong = "11111111"
	}
	if status, _ := verify(id, wrong); status != 401 {
		t.Fatal("wrong code accepted")
	}
	status, b := verify(id, code)
	if status != 200 {
		t.Fatalf("verify %d %s", status, b)
	}
	var p Principal
	_ = json.Unmarshal(b, &p)
	if p.User.ID == "owner" || len(p.Grants) != 0 {
		t.Fatal("identity wrongly granted access")
	}
	if status, _ = verify(id, code); status != 401 {
		t.Fatal("replayed challenge accepted")
	}
	id, code = start()
	departed.Store(true)
	if status, b = verify(id, code); status != 401 {
		t.Fatalf("reused TS client ID accepted: %d %s", status, b)
	}
	id, code = start()
	a.Query.Invalidate("ts")
	if status, b = verify(id, code); status != 401 {
		t.Fatalf("Query reconnect accepted stale identity: %d %s", status, b)
	}
}
