package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
)

const base = "/v0/resource/plugins/account-switch/"

var active switcher

type switcher struct {
	mu       sync.RWMutex
	key      [sha256.Size]byte
	path     string
	selected string
}

func handleMethod(method string, raw []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		var req struct {
			Config []byte `json:"config_yaml"`
		}
		if json.Unmarshal(raw, &req) != nil || !active.configure(req.Config) {
			return nil, errors.New("account-switch requires a key of at least 32 characters and a state_file")
		}
		return okEnvelope(map[string]any{
			"schema_version": pluginabi.SchemaVersion,
			"metadata": pluginapi.Metadata{
				Name:             "account-switch",
				Version:          "0.1.0",
				Author:           "Chaitanya Keyal",
				GitHubRepository: "https://github.com/Chaitanya-Keyal/cpa-plugin-account-switch",
			},
			"capabilities": map[string]bool{"management_api": true, "scheduler": true, "scheduler_across_priorities": true},
		})
	case pluginabi.MethodManagementRegister:
		return okEnvelope(pluginapi.ManagementRegistrationResponse{Resources: []pluginapi.ResourceRoute{{Path: "accounts"}, {Path: "select"}}})
	case pluginabi.MethodManagementHandle:
		var req pluginapi.ManagementRequest
		if json.Unmarshal(raw, &req) != nil {
			return okEnvelope(failure(401, "unauthorized"))
		}
		return okEnvelope(active.serve(req))
	case pluginabi.MethodSchedulerPick:
		var req pluginapi.SchedulerPickRequest
		if json.Unmarshal(raw, &req) != nil {
			return nil, errors.New("invalid scheduler request")
		}
		return okEnvelope(active.pick(req))
	default:
		return errorEnvelope("unknown_method", "unknown method"), nil
	}
}

func (s *switcher) configure(raw []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.path, s.selected, s.key = "", "", [sha256.Size]byte{}
	var cfg struct {
		Key  string `yaml:"key"`
		Path string `yaml:"state_file"`
	}
	if yaml.Unmarshal(raw, &cfg) != nil || utf8.RuneCountInString(cfg.Key) < 32 || strings.IndexFunc(cfg.Key, unicode.IsSpace) >= 0 || strings.TrimSpace(cfg.Path) == "" {
		return false
	}
	s.path = cfg.Path
	s.key = sha256.Sum256([]byte("Bearer " + cfg.Key))
	if b, err := os.ReadFile(s.path); err == nil {
		var id string
		if json.Unmarshal(b, &id) == nil {
			s.selected = id
		}
	}
	return true
}

// Called under the write lock. Publish the new choice only after the rename.
func (s *switcher) save(id string) error {
	f, err := os.CreateTemp(filepath.Dir(s.path), ".account-switch-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(id)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), s.path); err != nil {
		return err
	}
	s.selected = id
	return nil
}

func (s *switcher) serve(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	s.mu.Lock()
	defer s.mu.Unlock()
	auth := req.Headers.Values("Authorization")
	if s.path == "" || len(auth) != 1 {
		return failure(401, "unauthorized")
	}
	got := sha256.Sum256([]byte(auth[0]))
	if subtle.ConstantTimeCompare(s.key[:], got[:]) != 1 {
		return failure(401, "unauthorized")
	}
	if req.Method != "GET" || (req.Path != base+"accounts" && req.Path != base+"select") {
		return failure(404, "not found")
	}
	files, ok := logins()
	if !ok {
		return failure(503, "cannot list accounts")
	}
	return s.accounts(req, files)
}

func main() {}
