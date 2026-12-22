package main

import (
	"net/http"
	"strings"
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
}

func logins() ([]login, bool) {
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
	return out, true
}

func (f login) status(now time.Time) string {
	msg := strings.ToLower(f.Message)
	for _, phrase := range []string{"unauthorized", "invalid grant", "invalid_grant", "token_invalidated", "token expired", "authentication_error", "refresh_token_reused"} {
		if strings.Contains(msg, phrase) {
			return "signed-out"
		}
	}
	if f.Disabled || f.Status == "disabled" {
		return "disabled"
	}
	if f.Retry.After(now) {
		return "limited"
	}
	return "ok"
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
	selectAccount := req.Path == base+"select"
	id := s.selected
	if selectAccount {
		if len(req.Query["account"]) != 1 {
			return failure(400, "expected one account")
		}
		id = req.Query.Get("account")
	}
	out := listing{SchemaVersion: 1, Accounts: make([]account, 0, len(files))}
	now := time.Now()
	for _, f := range files {
		if f.Index == id {
			out.Selected = &id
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
		if f.Retry.After(now) {
			a.RetryAt = &f.Retry
		}
		out.Accounts = append(out.Accounts, a)
	}
	if selectAccount {
		if out.Selected == nil {
			return failure(404, "unknown account")
		}
		if s.save(id) != nil {
			return failure(500, "cannot save selection")
		}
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
