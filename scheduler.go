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
	// Decide again whenever another request or the user changed the state first.
	for {
		s.mu.RLock()
		st := s.state
		s.mu.RUnlock()
		if st.Selected == "" {
			return decision{}
		}
		// A missing candidate can mean a cooldown or a retry, not just a removed
		// login. Only defer to CPA if the login really left the host's inventory.
		files, ok := s.logins()
		if !ok {
			return reject(503, "Cannot check the selected ChatGPT account")
		}
		i := slices.IndexFunc(files, func(f login) bool { return f.Index == st.Selected })
		if i < 0 {
			return decision{}
		}
		now := time.Now()
		pinned, _ := r.Options.Metadata["pinned_auth_id"].(string)
		if !st.Auto || pinned != "" {
			return choose(r, files[i], now)
		}
		// After a failure CPA asks again and names the failed login. Moving on
		// from it within the request is the point of automatic mode.
		delete(r.Options.Metadata, "selected_auth_id")
		reason := files[i].leave(now)
		if reason == "" {
			return choose(r, files[i], now)
		}
		to := alternative(r, files, now)
		if to == "" {
			return exhausted(choose(r, files[i], now), files, now)
		}
		if !s.advance(st, move{From: st.Selected, To: to, At: now.UTC().Truncate(time.Second), Reason: reason}) {
			return choose(r, files[i], now)
		}
	}
}

// alternative is the usable login with the highest CPA priority, or empty.
func alternative(r pluginapi.SchedulerPickRequest, files []login, now time.Time) string {
	best, priority := "", 0
	for _, f := range files {
		i := slices.IndexFunc(r.Candidates, func(c pluginapi.SchedulerAuthCandidate) bool { return c.ID == f.ID && isLoginCandidate(c) })
		if i >= 0 && f.status(now) == "ok" && (best == "" || r.Candidates[i].Priority > priority) {
			best, priority = f.Index, r.Candidates[i].Priority
		}
	}
	return best
}

// advance saves the move. If the state changed meanwhile, for example because
// a parallel request already moved, it changes nothing. False: cannot save.
func (s *switcher) advance(from state, m move) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != from {
		return true
	}
	return s.save(state{Selected: m.To, Auto: true, Last: &m}) == nil
}

// exhausted answers with the earliest time any login can be used again.
func exhausted(d decision, files []login, now time.Time) decision {
	var earliest time.Time
	for _, f := range files {
		if status := f.status(now); (status == "limited" || status == "paused") && (earliest.IsZero() || f.retryAt(now).Before(earliest)) {
			earliest = f.retryAt(now)
		}
	}
	if !d.Reject || earliest.IsZero() {
		return d
	}
	d = reject(429, "No ChatGPT account is available")
	d.RejectRetryAfterSeconds = seconds(earliest.Sub(now))
	return d
}

func seconds(d time.Duration) int { return int(math.Ceil(d.Seconds())) }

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
	case "limited", "paused":
		d := reject(429, "Selected ChatGPT account is cooling down")
		d.RejectRetryAfterSeconds = seconds(f.Retry.Sub(now))
		return d
	}
	if !available {
		return reject(503, "Selected ChatGPT account is unavailable for this request")
	}
	return decision{Handled: true, AuthID: f.ID}
}
