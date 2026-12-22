package main

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const fakeKey = "0123456789abcdef0123456789abcdef"

func config(path, key string) []byte { return fmt.Appendf(nil, "state_file: %q\nkey: %q", path, key) }
func resource(path string) pluginapi.ManagementRequest {
	return pluginapi.ManagementRequest{Method: "GET", Path: base + path, Headers: http.Header{"Authorization": {"Bearer " + fakeKey}}, Query: url.Values{"account": {"a"}}}
}

func TestAuthenticationBeforeCallbacks(t *testing.T) {
	old := host
	defer func() { host = old }()
	host = func(string, any, any) bool { t.Fatal("host called before authentication"); return false }
	var s switcher
	path := filepath.Join(t.TempDir(), "choice")
	for _, key := range []string{"", fakeKey[:31], strings.Repeat("界", 20), strings.Repeat(" ", 35)} {
		if s.configure(config(path, key)) || s.serve(resource("accounts")).StatusCode != 401 {
			t.Fatal("invalid key accepted")
		}
	}
	if !s.configure(config(path, fakeKey)) {
		t.Fatal("valid config refused")
	}
	for _, route := range []string{"accounts", "select", "auto"} {
		r := resource(route)
		r.Query.Set("key", fakeKey)
		for _, headers := range [][]string{nil, {fakeKey}, {"Bearer " + fakeKey + "x"}, {"Bearer " + fakeKey, "Bearer " + fakeKey}} {
			r.Headers["Authorization"] = headers
			resp := s.serve(r)
			if resp.StatusCode != 401 || resp.Headers.Get("Cache-Control") != "no-store" || string(resp.Body) != `{"error":"unauthorized"}` {
				t.Fatalf("unexpected failure: %+v", resp)
			}
		}
	}
}

func TestSwitchAndRestart(t *testing.T) {
	old := host
	defer func() { host = old }()
	files := `[{"id":"file","auth_index":"a","provider":"codex","account_type":"oauth"},{"id":"private","auth_index":"b","provider":"codex","account_type":"api_key","account":"secret"},{"id":"other","auth_index":"c","provider":"other","account_type":"oauth"}]`
	host = func(method string, payload, result any) bool {
		switch method {
		case pluginabi.MethodHostAuthList:
			return decodeResult([]byte(`{"ok":true,"result":{"files":`+files+`}}`), result)
		case pluginabi.MethodHostAuthGet:
			if payload.(pluginapi.HostAuthGetRequest).AuthIndex != "a" {
				t.Fatal("read an unrelated credential")
			}
			return decodeResult([]byte(`{"ok":true,"result":{"json":{"access_token":"secret","plan_type":"plus"}}}`), result)
		}
		t.Fatal(method)
		return false
	}
	path := filepath.Join(t.TempDir(), "choice")
	var s switcher
	if !s.configure(config(path, fakeKey)) {
		t.Fatal("configuration refused")
	}
	r := pluginapi.SchedulerPickRequest{Providers: []string{"codex"}, Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "other", Provider: "codex"}, {ID: "file", Provider: "codex"}}}
	if s.pick(r).Handled {
		t.Fatal("overrode default routing")
	}
	sel := resource("select")
	got := s.serve(sel)
	want := `{"schemaVersion":1,"selected":"a","auto":false,"lastAutoSwitch":null,"accounts":[{"id":"a","email":null,"accountId":null,"plan":"plus","status":"ok","retryAt":null}]}`
	if got.StatusCode != 200 || string(got.Body) != want || got.Headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("response: %s", got.Body)
	}
	if s.pick(r).AuthID != "file" {
		t.Fatal("not switched")
	}
	if st, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0600 {
		t.Fatalf("state mode: %v %v", st, err)
	}
	sel.Query.Set("account", "b")
	if s.serve(sel).StatusCode != 404 {
		t.Fatal("accepted an unknown login")
	}
	var restarted switcher
	if !restarted.configure(config(path, fakeKey)) || restarted.pick(r).AuthID != "file" {
		t.Fatal("choice lost")
	}
	r.Candidates = r.Candidates[:1]
	if !restarted.pick(r).Reject {
		t.Fatal("hopped to another account")
	}
	files = `[]`
	if restarted.pick(r).Handled || !strings.Contains(string(restarted.serve(resource("accounts")).Body), `"selected":null`) {
		t.Fatal("removed login still selected")
	}
	if err := os.WriteFile(path, []byte(`"a" trailing garbage`), 0600); err != nil {
		t.Fatal(err)
	}
	if !s.configure(config(path, fakeKey)) || s.state.Selected != "" {
		t.Fatal("accepted corrupt state")
	}
}

func TestUnavailableAndPinned(t *testing.T) {
	now := time.Now()
	r := pluginapi.SchedulerPickRequest{Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "b", Provider: "codex"}}}
	for _, tc := range []struct {
		f     login
		code  int
		delay int
	}{
		{login{Disabled: true}, 503, 0}, {login{Message: "unauthorized (refresh token invalid)"}, 401, 0}, {login{Retry: now.Add(1500 * time.Millisecond)}, 429, 2},
	} {
		d := choose(r, tc.f, now)
		if !d.Handled || !d.Reject || d.RejectHTTPStatus != tc.code || d.RejectRetryAfterSeconds != tc.delay {
			t.Fatalf("decision: %+v", d)
		}
	}
	r.Options.Metadata = map[string]any{"pinned_auth_id": "b"}
	if d := choose(r, login{ID: "a"}, now); !d.Reject || d.RejectHTTPStatus != 409 {
		t.Fatal("stale pin accepted")
	}
	r.Candidates = append(r.Candidates, pluginapi.SchedulerAuthCandidate{ID: "c", Provider: "other"})
	if d := choose(r, login{ID: "a"}, now); d.Handled || len(d.ExcludeCandidates) != 1 || d.ExcludeCandidates[0] != "b" {
		t.Fatal("changed other provider routing")
	}
}

func TestCodexAPIKeyRouteIsIndependent(t *testing.T) {
	old := host
	defer func() { host = old }()
	host = func(string, any, any) bool { t.Fatal("API-key-only route consulted OAuth inventory"); return false }
	s := switcher{state: state{Selected: "a"}}
	r := pluginapi.SchedulerPickRequest{Providers: []string{"codex"}, Model: "api/other", Candidates: []pluginapi.SchedulerAuthCandidate{{Provider: "codex", ID: "codex:apikey:example", Attributes: map[string]string{"source": "config:codex[example]", "config_index": "0", "auth_kind": "apikey"}}}}
	if d := s.pick(r); d.Handled || len(d.ExcludeCandidates) != 0 {
		t.Fatal(d)
	}
}

func TestCooldownDoesNotSpillToAnotherLogin(t *testing.T) {
	now := time.Now()
	f := login{ID: "a", Retry: now.Add(time.Minute)}
	r := pluginapi.SchedulerPickRequest{Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "b", Provider: "codex", Attributes: map[string]string{"auth_kind": "oauth"}}}}
	if d := choose(r, f, now); !d.Handled || !d.Reject || d.RejectHTTPStatus != 429 || d.RejectRetryAfterSeconds != 60 {
		t.Fatalf("wrong cooldown: %+v", d)
	}
	r.Candidates = append(r.Candidates, pluginapi.SchedulerAuthCandidate{ID: "key", Provider: "codex", Attributes: map[string]string{"auth_kind": "apikey"}})
	if d := choose(r, f, now); d.Handled || len(d.ExcludeCandidates) != 1 || d.ExcludeCandidates[0] != "b" {
		t.Fatalf("wrong mixed route: %+v", d)
	}
}

// CPA ignores a plugin whose registration lacks any of these.
func TestRegistrationIsComplete(t *testing.T) {
	request, _ := json.Marshal(map[string]any{"config_yaml": config(filepath.Join(t.TempDir(), "choice.json"), fakeKey)})
	raw, err := handleMethod(pluginabi.MethodPluginRegister, request)
	var got struct {
		Result struct{ Metadata pluginapi.Metadata }
	}
	if err != nil || json.Unmarshal(raw, &got) != nil {
		t.Fatalf("register: %s %v", raw, err)
	}
	if m := got.Result.Metadata; m.Name == "" || m.Version == "" || m.Author == "" || m.GitHubRepository == "" {
		t.Fatalf("incomplete metadata: %+v", m)
	}
}
