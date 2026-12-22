package main

import (
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const limitError = `{"error":{"type":"usage_limit_reached","message":"limit","resets_in_seconds":3600}}`

// autoSwitcher has login a chosen and automatic mode on. The returned function
// replaces what the fake host reports about one login.
func autoSwitcher(t *testing.T, saved string) (*switcher, func(login)) {
	t.Helper()
	var mu sync.Mutex
	files := map[string]login{}
	set := func(f login) {
		mu.Lock()
		defer mu.Unlock()
		f.ID, f.Provider, f.Kind = "file-"+f.Index, "codex", "oauth"
		files[f.Index] = f
	}
	for _, id := range []string{"a", "b", "c"} {
		set(login{Index: id})
	}
	old := host
	t.Cleanup(func() { host = old })
	host = func(method string, _, result any) bool {
		mu.Lock()
		defer mu.Unlock()
		if method != pluginabi.MethodHostAuthList {
			return decodeResult([]byte(`{"ok":true,"result":{"json":{}}}`), result)
		}
		list := []login{}
		for _, id := range slices.Sorted(maps.Keys(files)) {
			list = append(list, files[id])
		}
		raw, _ := json.Marshal(map[string]any{"ok": true, "result": map[string]any{"files": list}})
		return decodeResult(raw, result)
	}
	path := filepath.Join(t.TempDir(), "choice")
	if err := os.WriteFile(path, []byte(saved), 0600); err != nil {
		t.Fatal(err)
	}
	s := &switcher{}
	if !s.configure(config(path, fakeKey)) {
		t.Fatal("configuration refused")
	}
	return s, set
}

const autoOn = `{"selected":"a","auto":true,"lastAutoSwitch":null}`

func request(candidates ...string) pluginapi.SchedulerPickRequest {
	r := pluginapi.SchedulerPickRequest{Options: pluginapi.SchedulerOptions{Metadata: map[string]any{}}}
	for _, id := range candidates {
		r.Candidates = append(r.Candidates, pluginapi.SchedulerAuthCandidate{ID: "file-" + id, Provider: "codex"})
	}
	return r
}

func TestAutoMovesOnlyForRealReasons(t *testing.T) {
	later := time.Now().Add(time.Hour)
	for _, tc := range []struct {
		name, saved string
		f           login
		reason      string
		code        int
	}{
		{"usage limit", autoOn, login{Message: limitError, Retry: later}, "limited", 0},
		{"limit after a token refresh", autoOn, login{Message: "credential_quota", Retry: later}, "limited", 0},
		{"signed out", autoOn, login{Message: "unauthorized (refresh token invalid)"}, "signed-out", 0},
		{"disabled", autoOn, login{Disabled: true}, "disabled", 0},
		{"5xx", autoOn, login{Message: `{"error":{"message":"overloaded"}}`, Retry: later}, "", 429},
		{"other 429", autoOn, login{Message: `{"error":{"type":"rate_limit_exceeded"}}`, Retry: later}, "", 429},
		{"sign-in being retried", autoOn, login{Message: "token expired"}, "", 401},
		{"one model only", autoOn, login{Message: limitError}, "", 503},
		{"mode off", `{"selected":"a"}`, login{Message: limitError, Retry: later}, "", 429},
		{"old state file", `"a"`, login{Message: limitError, Retry: later}, "", 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, set := autoSwitcher(t, tc.saved)
			tc.f.Index = "a"
			set(tc.f)
			d := s.pick(request("b", "c"))
			if tc.reason == "" {
				if !d.Reject || d.RejectHTTPStatus != tc.code || s.state.Selected != "a" || s.state.Last != nil {
					t.Fatalf("moved: %+v %+v", d, s.state)
				}
				return
			}
			if d.AuthID != "file-b" || s.state.Selected != "b" || s.state.Last == nil || s.state.Last.From != "a" || s.state.Last.To != "b" || s.state.Last.Reason != tc.reason {
				t.Fatalf("not moved: %+v %+v", d, s.state)
			}
			restarted := &switcher{}
			if !restarted.configure(config(s.path, fakeKey)) || restarted.state.Selected != "b" || !restarted.state.Auto || *restarted.state.Last != *s.state.Last {
				t.Fatalf("state lost: %+v", restarted.state)
			}
		})
	}
}

func TestAutoMovesOnceForParallelFailures(t *testing.T) {
	s, set := autoSwitcher(t, autoOn)
	set(login{Index: "a", Message: limitError, Retry: time.Now().Add(time.Hour)})
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			r := request("b", "c")
			r.Options.Metadata["selected_auth_id"] = "file-a"
			if d := s.pick(r); d.AuthID != "file-b" {
				t.Errorf("wrong login: %+v", d)
			}
		})
	}
	wg.Wait()
	first := *s.state.Last
	// The old login recovers and then fails again: neither moves the choice.
	for _, f := range []login{{Index: "a"}, {Index: "a", Message: limitError, Retry: time.Now().Add(time.Hour)}} {
		set(f)
		r := request("b", "c")
		r.Options.Metadata["selected_auth_id"] = "file-a"
		if d := s.pick(r); d.AuthID != "file-b" || *s.state.Last != first {
			t.Fatalf("bounced: %+v %+v", d, s.state)
		}
	}
}

func TestAutoWithoutUsableLogin(t *testing.T) {
	s, set := autoSwitcher(t, autoOn)
	now := time.Now()
	set(login{Index: "a", Message: limitError, Retry: now.Add(time.Hour)})
	set(login{Index: "b", Message: limitError, Retry: now.Add(10 * time.Minute)})
	set(login{Index: "c", Message: "unauthorized"})
	d := s.pick(request("c"))
	if !d.Reject || d.RejectHTTPStatus != 429 || d.RejectRetryAfterSeconds < 598 || d.RejectRetryAfterSeconds > 600 || s.state.Selected != "a" {
		t.Fatalf("wrong refusal: %+v %+v", d, s.state)
	}
}

func TestAutoPrefersPriorityAndSkipsPins(t *testing.T) {
	s, set := autoSwitcher(t, autoOn)
	set(login{Index: "a", Message: limitError, Retry: time.Now().Add(time.Hour)})
	r := request("b", "c")
	r.Options.Metadata["pinned_auth_id"] = "file-b"
	if d := s.pick(r); d.RejectHTTPStatus != 409 || s.state.Selected != "a" {
		t.Fatalf("moved for a pinned connection: %+v", d)
	}
	delete(r.Options.Metadata, "pinned_auth_id")
	r.Candidates[1].Priority = 5
	if d := s.pick(r); d.AuthID != "file-c" {
		t.Fatalf("ignored priority: %+v", d)
	}
}

func TestAutoNeedsASavedMove(t *testing.T) {
	s, set := autoSwitcher(t, autoOn)
	set(login{Index: "a", Message: limitError, Retry: time.Now().Add(time.Hour)})
	s.path = filepath.Join(s.path, "missing", "choice")
	if d := s.pick(request("b")); d.RejectHTTPStatus != 429 || s.state.Selected != "a" {
		t.Fatalf("moved without saving: %+v", d)
	}
}

func TestAutoRoute(t *testing.T) {
	s, set := autoSwitcher(t, `"a"`)
	call := func(path string, q url.Values) (int, string) {
		r := resource(path)
		r.Query = q
		resp := s.serve(r)
		return resp.StatusCode, string(resp.Body)
	}
	for _, q := range []url.Values{nil, {"enabled": {""}}, {"enabled": {"1"}}, {"enabled": {"true", "false"}}} {
		if code, _ := call("auto", q); code != 400 || s.state.Auto {
			t.Fatalf("accepted %v", q)
		}
	}
	if code, body := call("auto", url.Values{"enabled": {"true"}}); code != 200 || !strings.Contains(body, `"selected":"a","auto":true,"lastAutoSwitch":null`) {
		t.Fatal(code, body)
	}
	set(login{Index: "a", Message: limitError, Retry: time.Now().Add(time.Hour)})
	set(login{Index: "c", Message: "overloaded", Retry: time.Now().Add(time.Minute)})
	s.pick(request("b"))
	_, body := call("accounts", nil)
	for _, want := range []string{`"selected":"b"`, `"from":"a","to":"b","at":"20`, `Z","reason":"limited"}`, `"status":"limited"`, `"status":"paused"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("no %s in %s", want, body)
		}
	}
	if _, body = call("select", url.Values{"account": {"c"}}); !strings.Contains(body, `"selected":"c","auto":true,"lastAutoSwitch":{"from":"a"`) {
		t.Fatal(body)
	}
	if _, body = call("auto", url.Values{"enabled": {"false"}}); !strings.Contains(body, `"selected":"c","auto":false`) {
		t.Fatal(body)
	}
}

func TestRememberedLimit(t *testing.T) {
	s, set := autoSwitcher(t, autoOn)
	now := time.Now()
	set(login{Index: "a", Message: "stream closed", Retry: now.Add(time.Hour)})
	status := func(at time.Time) string { files, _ := s.logins(); return files[0].status(at) }
	report := func(rec string) {
		raw, _ := json.Marshal(json.RawMessage(rec))
		var r usageRecord
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		s.limits.observe(r, now)
	}
	failed := func(body string) string {
		raw, _ := json.Marshal(map[string]any{"AuthIndex": "a", "Failed": true, "Failure": map[string]any{"StatusCode": 429, "Body": body}})
		return string(raw)
	}
	success := func(at time.Time) string {
		raw, _ := json.Marshal(map[string]any{"AuthIndex": "a", "RequestedAt": at})
		return string(raw)
	}
	report(failed(`{"error":{"type":"rate_limit_exceeded","resets_in_seconds":3600}}`))
	if got := status(now); got != "paused" {
		t.Fatal(got)
	}
	report(failed(strings.Replace(limitError, "3600", "600", 1)))
	report(success(now.Add(-time.Second)))
	if got := status(now); got != "limited" {
		t.Fatal(got)
	}
	if got := status(now.Add(11 * time.Minute)); got != "paused" {
		t.Fatal("remembered past its reset", got)
	}
	set(login{Index: "a", Message: "stream closed", Retry: now.Add(time.Minute)})
	if files, _ := s.logins(); !files[0].retryAt(now).Equal(now.Add(10 * time.Minute)) {
		t.Fatal("wrong reset time", files[0].retryAt(now))
	}
	report(success(now.Add(time.Second)))
	if got := status(now); got != "paused" {
		t.Fatal("remembered after a success", got)
	}
}
