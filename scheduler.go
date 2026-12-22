package main

import (
	"math"
	"slices"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type decision = pluginapi.SchedulerPickResponse

func reject(status int, reason string) decision {
	return decision{Handled: true, Reject: true, RejectHTTPStatus: status, RejectReason: reason}
}

// CPA v8.1.23 marks configured Codex keys as apikey and file logins as oauth.
// An unmarked Codex candidate must not become an escape from the selected login.
func isLoginCandidate(c pluginapi.SchedulerAuthCandidate) bool {
	kind := c.Attributes["auth_kind"]
	return c.Provider == "codex" && kind != "apikey" && kind != "api_key"
}

func (s *switcher) pick(r pluginapi.SchedulerPickRequest) decision {
	if !slices.ContainsFunc(r.Candidates, isLoginCandidate) {
		return decision{}
	}
	s.mu.RLock()
	id := s.selected
	s.mu.RUnlock()
	if id == "" {
		return decision{}
	}
	// A missing candidate can mean a cooldown or a retry, not just a removed
	// login. Only defer to CPA if the login really left the host's inventory.
	files, ok := logins()
	if !ok {
		return reject(503, "Cannot check the selected ChatGPT account")
	}
	for _, f := range files {
		if f.Index == id {
			return choose(r, f, time.Now())
		}
	}
	return decision{}
}

func choose(r pluginapi.SchedulerPickRequest, f login, now time.Time) decision {
	var excluded []string
	available, other := false, false
	for _, c := range r.Candidates {
		switch {
		case !isLoginCandidate(c):
			other = true
		case c.ID == f.ID:
			available = true
		default:
			excluded = append(excluded, c.ID)
		}
	}
	// Do not give Codex preference over another provider on a shared route.
	if other {
		return decision{ExcludeCandidates: excluded}
	}
	if pinned, _ := r.Options.Metadata["pinned_auth_id"].(string); pinned != "" && pinned != f.ID {
		return reject(409, "ChatGPT account changed; reconnect and resend the full conversation")
	}
	if previous, _ := r.Options.Metadata["selected_auth_id"].(string); previous != "" && previous != f.ID {
		return reject(503, "ChatGPT account changed during the request; retry")
	}
	switch f.status(now) {
	case "disabled":
		return reject(503, "Selected ChatGPT account is disabled")
	case "signed-out":
		return reject(401, "Selected ChatGPT account is signed out")
	case "limited":
		d := reject(429, "Selected ChatGPT account is cooling down")
		d.RejectRetryAfterSeconds = int(math.Ceil(f.Retry.Sub(now).Seconds()))
		return d
	}
	if !available {
		return reject(503, "Selected ChatGPT account is unavailable for this request")
	}
	return decision{Handled: true, AuthID: f.ID}
}
