package main

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// Decode only this subset of host.auth.list: even the host's Account field
// can contain an API key. The public ID is the opaque index, not a filename.
type login struct {
	ID       string    `json:"id"`
	Index    string    `json:"auth_index"`
	Provider string    `json:"provider"`
	Kind     string    `json:"account_type"`
	Email    string    `json:"email"`
	Disabled bool      `json:"disabled"`
	Status   string    `json:"status"`
	Message  string    `json:"status_message"`
	Retry    time.Time `json:"next_retry_after"`
	Limit    time.Time `json:"-"` // reset time of a remembered usage limit
}

// CPA keeps only a login's latest error, so a later one can hide a usage limit
// that still holds. limits remembers those from CPA's usage records.
type limits struct {
	mu   sync.Mutex
	last map[string]limit
}

type limit struct{ until, seen time.Time }

// Decode only this subset: a usage record also names the client's API key.
type usageRecord struct {
	AuthIndex   string
	RequestedAt time.Time
	Failed      bool
	Failure     struct{ Body string }
}

func (l *limits) observe(rec usageRecord, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !rec.Failed {
		// A success that started before the limit says nothing about it.
		if old, ok := l.last[rec.AuthIndex]; ok && rec.RequestedAt.After(old.seen) {
			delete(l.last, rec.AuthIndex)
		}
		return
	}
	if !usageLimit(rec.Failure.Body) {
		return
	}
	var body struct {
		Error struct {
			At int64 `json:"resets_at"`
			In int64 `json:"resets_in_seconds"`
		} `json:"error"`
	}
	_ = json.Unmarshal([]byte(rec.Failure.Body), &body)
	until := time.Unix(body.Error.At, 0)
	if !until.After(now) {
		until = now.Add(time.Duration(body.Error.In) * time.Second)
	}
	if until.After(now) {
		if l.last == nil {
			l.last = map[string]limit{}
		}
		l.last[rec.AuthIndex] = limit{until, now}
	}
}

// usageLimit recognises ChatGPT's usage limit errors, and the reason CPA shows
// in their place after a token refresh. Other 429s and 5xx are not limits.
func usageLimit(message string) bool {
	return containsAny(message, "usage_limit_reached", "subscription_sharing_usage_limit_exceeded", "insufficient_quota", "credit_balance_exhausted", "credential_quota")
}

func containsAny(text string, phrases ...string) bool {
	text = strings.ToLower(text)
	return slices.ContainsFunc(phrases, func(p string) bool { return strings.Contains(text, p) })
}

func (s *switcher) logins() ([]login, bool) {
	var list struct {
		Files []login `json:"files"`
	}
	if !host(pluginabi.MethodHostAuthList, struct{}{}, &list) || list.Files == nil {
		return nil, false
	}
	out := list.Files[:0]
	for _, f := range list.Files {
		if f.Provider == "codex" && f.Kind == "oauth" && f.ID != "" && f.Index != "" {
			out = append(out, f)
		}
	}
	s.limits.mu.Lock()
	defer s.limits.mu.Unlock()
	for i := range out {
		out[i].Limit = s.limits.last[out[i].Index].until
	}
	return out, true
}

func (f login) status(now time.Time) string {
	if containsAny(f.Message, "unauthorized", "invalid grant", "invalid_grant", "token_invalidated", "token expired", "authentication_error", "refresh_token_reused") {
		return "signed-out"
	}
	if f.Disabled || f.Status == "disabled" {
		return "disabled"
	}
	if !f.Retry.After(now) {
		return "ok"
	}
	if usageLimit(f.Message) || f.Limit.After(now) {
		return "limited"
	}
	return "paused"
}

// retryAt is when the login can be used again. After a later short error, CPA's
// time can be earlier than the reset of a usage limit that still holds.
func (f login) retryAt(now time.Time) time.Time {
	if f.status(now) == "limited" && f.Limit.After(f.Retry) {
		return f.Limit
	}
	return f.Retry
}

// leave is the reason automatic mode moves away from the login, or empty.
func (f login) leave(now time.Time) string {
	status := f.status(now)
	switch {
	case status == "ok", status == "paused":
		return ""
	// CPA is still retrying the sign-in on its own.
	case f.Message == "token expired", f.Message == "invalid grant (retrying)":
		return ""
	}
	return status
}

type account struct {
	ID        string     `json:"id"`
	Email     *string    `json:"email"`
	AccountID *string    `json:"accountId"`
	Plan      string     `json:"plan"`
	Status    string     `json:"status"`
	RetryAt   *time.Time `json:"retryAt"`
}

type listing struct {
	SchemaVersion int       `json:"schemaVersion"`
	Selected      *string   `json:"selected"`
	Auto          bool      `json:"auto"`
	Last          *move     `json:"lastAutoSwitch"`
	Accounts      []account `json:"accounts"`
}

func nullable(value string) *string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return &value
}

func (s *switcher) accounts(req pluginapi.ManagementRequest, files []login) pluginapi.ManagementResponse {
	next := s.state
	switch req.Path {
	case base + "select":
		if len(req.Query["account"]) != 1 {
			return failure(400, "expected one account")
		}
		next.Selected = req.Query.Get("account")
	case base + "auto":
		enabled := req.Query["enabled"]
		if len(enabled) != 1 || enabled[0] != "true" && enabled[0] != "false" {
			return failure(400, "expected enabled=true or enabled=false")
		}
		next.Auto = enabled[0] == "true"
	}
	out := listing{SchemaVersion: 1, Auto: next.Auto, Last: next.Last, Accounts: make([]account, 0, len(files))}
	now := time.Now()
	for _, f := range files {
		if f.Index == next.Selected {
			out.Selected = &next.Selected
		}
		var doc struct {
			JSON struct {
				AccountID string `json:"account_id"`
				Plan      string `json:"plan_type"`
			} `json:"json"`
		}
		if !host(pluginabi.MethodHostAuthGet, pluginapi.HostAuthGetRequest{AuthIndex: f.Index}, &doc) {
			return failure(503, "cannot read account details")
		}
		a := account{ID: f.Index, Email: nullable(f.Email), AccountID: nullable(doc.JSON.AccountID), Plan: doc.JSON.Plan, Status: f.status(now)}
		if at := f.retryAt(now); at.After(now) {
			a.RetryAt = &at
		}
		out.Accounts = append(out.Accounts, a)
	}
	if req.Path == base+"select" && out.Selected == nil {
		return failure(404, "unknown account")
	}
	if req.Path != base+"accounts" && s.save(next) != nil {
		return failure(500, "cannot save selection")
	}
	return reply(200, out)
}

func failure(code int, msg string) pluginapi.ManagementResponse {
	return reply(code, map[string]string{"error": msg})
}
func reply(code int, v any) pluginapi.ManagementResponse {
	body, _ := json.Marshal(v)
	return pluginapi.ManagementResponse{StatusCode: code, Headers: http.Header{"Content-Type": {"application/json"}, "Cache-Control": {"no-store"}}, Body: body}
}
