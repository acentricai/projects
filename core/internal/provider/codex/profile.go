package codex

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
	"github.com/gofrs/flock"
)

// Tool selection is release-specific. Recheck the wire tests before upgrading.
const cliVersion = "0.179.0"

// Version is the Codex CLI release that this package works with.
const Version = cliVersion

var (
	ErrProfileBusy  = provider.ErrProfileBusy
	ErrUnknownModel = fmt.Errorf("codex: model outside the tested execution catalog: %w", provider.ErrModel)
	ErrVersion      = errors.New("codex: requires codex-cli " + cliVersion)
)

// Execution metadata from openai/codex rust-v0.179.0 models-manager/models.json.
// This is deliberately separate from subscription entitlement and discovery.
var executionModels = []struct {
	name, effort string
	window       int
	updates      bool
}{
	{"gpt-6.3-astra", "low", 272000, true},
	{"gpt-6.2-sol", "low", 500000, true},
	{"gpt-6.2-astra", "low", 272000, true},
	{"gpt-6-astra", "low", 272000, true},
	{"gpt-6.1-sol", "low", 500000, true},
	{"gpt-6.1-terra", "low", 500000, true},
	{"gpt-6-sol", "medium", 272000, false},
	{"gpt-6-luna", "medium", 272000, false},
	{"gpt-5.6-sol", "low", 272000, false},
}

func catalogJSON(managed bool) ([]byte, error) {
	var models []obj
	for i, m := range executionModels {
		models = append(models, obj{
			"base_instructions": "Follow the application instructions.", "slug": m.name, "display_name": m.name, "priority": i + 1, "visibility": "list", "supported_in_api": true,
			"default_reasoning_level": m.effort, "supported_reasoning_levels": []obj{{"effort": m.effort, "description": m.effort}},
			"context_window": m.window, "max_context_window": 872000, "comp_hash": "3000",
			"truncation_policy": obj{"mode": "tokens", "limit": 10000}, "support_verbosity": true, "default_verbosity": "low",
			"prefer_websockets": true, "supports_parallel_tool_calls": true, "use_responses_lite": true,
			"supports_reasoning_effort_updates": m.updates, "default_reasoning_summary": "none",
			"include_apps_usage_instructions": false, "include_skills_usage_instructions": false, "include_plugin_usage_instructions": false,
			"shell_type": "disabled", "tool_mode": "direct", "multi_agent_version": "disabled",
			"apply_patch_tool_type": nil, "experimental_supported_tools": []string{}, "supports_search_tool": false,
		})
		if managed {
			// Without tier metadata Codex silently drops the requested priority.
			models[i]["service_tiers"] = []obj{{"id": "priority", "name": "Fast", "description": "Fast"}}
			models[i]["additional_speed_tiers"] = []string{"priority"}
		}
	}
	return json.Marshal(obj{"models": models})
}

const disabledFeatures = "shell_tool view_image sleep_tool deferred_executor code_mode code_mode_only search_tool request_permissions_tool config_tools multi_agent apps tool_search tool_suggest image_generation plugins send_message_to_user_async goals token_budget current_time_reminder"

func configuration(path string) []byte {
	var b strings.Builder
	b.WriteString(`# Managed by provider-sdk for Codex ` + cliVersion + `
web_search = "disabled"
cli_auth_credentials_store = "file"
include_permissions_instructions = false
include_apps_instructions = false
include_collaboration_mode_instructions = false
include_environment_context = false
project_doc_max_bytes = 0
skills.include_instructions = false
tools.experimental_request_user_input.enabled = false
tools.update_plan.enabled = false
features.multi_agent_v2 = { enabled = false, disable_native_tools = true }
`)
	if path != "" {
		fmt.Fprintf(&b, "model_catalog_json = %q\n", path)
	}
	for _, name := range strings.Fields(disabledFeatures) {
		fmt.Fprintf(&b, "features.%s = false\n", name)
	}
	return []byte(b.String())
}

type profile struct {
	sessionCatalog             string
	sessionModels              []byte
	home, work, catalog, index string
	settings, models           []byte
	lock                       *flock.Flock
	mu                         sync.Mutex
	state                      state
}
type state struct {
	Owner    string
	Identity string `json:",omitempty"`
	Policy   string
	Threads  map[string]binding
}
type binding struct {
	Attachment    string `json:",omitempty"` // thread-scoped overrides at the native position
	AutoCompactAt int64  `json:",omitempty"`
	// During a return, Thread is the candidate fork. The original stays
	// untouched until the first turn on the fork commits.
	ReturnSource string `json:",omitempty"`
	Thread       string
	Config       string
	Model        string `json:",omitempty"`
	Usage        *counts
	LastTurn     string `json:",omitempty"`
	// A missing LastTurn alone is ambiguous after Restore or on older profiles.
	FirstRun bool `json:",omitempty"`
	checkpoint.Record
}

func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// Use a single writer for the native profile, including credential refresh,
// thread metadata and the SDK's commit markers.
func acquire(home, account, backend string) (*profile, error) {
	root, err := filepath.EvalSymlinks(home)
	if err != nil {
		return nil, err
	}
	if user, err := os.UserHomeDir(); err == nil {
		personal, _ := filepath.EvalSymlinks(filepath.Join(user, ".codex"))
		if root == personal || root == user || root == "/" {
			return nil, fmt.Errorf("%w: use a dedicated profile", ErrIsolation)
		}
	}
	dir := filepath.Join(root, ".provider-sdk")
	p := &profile{home: root, work: filepath.Join(dir, "work"), catalog: filepath.Join(dir, "models.json"), index: filepath.Join(dir, "sessions.json")}
	p.sessionCatalog = filepath.Join(dir, "session-models.json")
	p.sessionModels, err = catalogJSON(true)
	if err != nil {
		return nil, err
	}
	p.models, err = catalogJSON(false)
	if err != nil {
		return nil, err
	}
	p.settings = configuration("")
	p.lock = flock.New(filepath.Join(root, ".provider-sdk.lock"))
	ok, err := p.lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !ok {
		p.lock.Close()
		return nil, ErrProfileBusy
	}
	if err := p.prepare(dir, account, backend); err != nil {
		p.lock.Close()
		return nil, err
	}
	return p, nil
}

func (p *profile) prepare(dir, account, backend string) error {
	owner := digest([]byte(backend + "\x00" + account))
	policy := digest(bytes.Join([][]byte{p.settings, p.models, p.sessionModels}, nil))
	cfg := filepath.Join(p.home, "config.toml")
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		// Never take over an existing Codex configuration.
		if _, err := os.Lstat(cfg); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: existing config.toml", ErrIsolation)
		}
		if err := os.Mkdir(dir, 0700); err != nil {
			return err
		}
		if err := os.Mkdir(p.work, 0700); err != nil {
			return err
		}
		if err := os.WriteFile(p.catalog, p.models, 0600); err != nil {
			return err
		}
		f, err := os.OpenFile(cfg, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = f.Write(p.settings)
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if err := checkpoint.WriteBytes(p.sessionCatalog, p.sessionModels); err != nil {
			return err
		}
		p.state = state{Owner: owner, Policy: policy, Threads: map[string]binding{}}
		if err := p.save(); err != nil {
			return err
		}
	}
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		return ErrIsolation
	}
	if st, err := os.Lstat(p.index); err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("%w: invalid session index", ErrIsolation)
	}
	data, err := os.ReadFile(p.index)
	if err != nil || checkpoint.Decode(p.index, data, &p.state) != nil || p.state.Owner != owner || p.state.Threads == nil || (p.state.Identity != "" && len(p.state.Identity) != 64) {
		return fmt.Errorf("%w: missing or incompatible session index", ErrIsolation)
	}
	for key, record := range p.state.Threads {
		if record.ReturnSource != "" && (record.ReturnSource == record.Thread || record.Interrupted == nil || record.LastTurn == "" || record.LastCommitted == nil) {
			return ErrIsolation
		}
		if record.AutoCompactAt < 0 || len(key) != 64 || record.Thread == "" || len(record.Config) != 64 || !record.Valid() || (record.FirstRun && (record.Interrupted == nil || record.LastTurn != "" || record.LastCommitted != nil)) {
			return fmt.Errorf("%w: invalid session binding", ErrIsolation)
		}
	}
	if p.state.Policy == policy {
		return p.verify()
	}
	// 7A installed the restricted execution catalog globally, masking
	// subscription discovery. Accept exactly its original bytes and digest.
	// Writing config first makes a restart between the two renames safe.
	old := configuration(p.catalog)
	if p.state.Policy != digest(append(bytes.Clone(old), p.models...)) {
		return ErrIsolation
	}
	// Profiles predating managed sessions did not have a second catalog.
	if _, err := os.Lstat(p.sessionCatalog); errors.Is(err, os.ErrNotExist) {
		if err := checkpoint.WriteBytes(p.sessionCatalog, p.sessionModels); err != nil {
			return err
		}
	}
	if err := p.verify(); err != nil {
		if err := p.verifyConfig(old); err != nil {
			return err
		}
		if err := checkpoint.WriteBytes(cfg, p.settings); err != nil {
			return err
		}
	}
	p.state.Policy = policy
	return p.save()
}

func (p *profile) verify() error { return p.verifyConfig(p.settings) }

func (p *profile) verifyConfig(settings []byte) error {
	for _, d := range []string{filepath.Dir(p.index), p.work} {
		if st, err := os.Lstat(d); err != nil || !st.IsDir() {
			return fmt.Errorf("%w: invalid SDK directory", ErrIsolation)
		}
	}
	for path, want := range map[string][]byte{filepath.Join(p.home, "config.toml"): settings, p.catalog: p.models, p.sessionCatalog: p.sessionModels} {
		st, err := os.Lstat(path)
		if err != nil || !st.Mode().IsRegular() {
			return fmt.Errorf("%w: missing %s", ErrIsolation, filepath.Base(path))
		}
		data, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(data, want) {
			return fmt.Errorf("%w: changed %s", ErrIsolation, filepath.Base(path))
		}
	}
	return nil
}

func (p *profile) save() error {
	return checkpoint.Write(p.index, p.state)
}
func (p *profile) lookup(key string) binding {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state.Threads[key]
}
func (p *profile) record(key string, b binding) error {
	return p.replace(key, &b)
}

// A nil replacement removes just this binding from the shared index.
func (p *profile) replace(key string, b *binding) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	previous, hadPrevious := p.state.Threads[key]
	if b == nil {
		delete(p.state.Threads, key)
	} else {
		p.state.Threads[key] = *b
	}
	if err := p.save(); err != nil {
		// A failed commit must retain the preceding write-ahead marker,
		// including when another session later saves the entire index.
		if !errors.Is(err, provider.ErrSessionLost) {
			if hadPrevious {
				p.state.Threads[key] = previous
			} else {
				delete(p.state.Threads, key)
			}
		}
		return fmt.Errorf("codex: save session: %w", err)
	}
	return nil
}

func checkVersion(ctx context.Context, binary string) error {
	cmd := exec.CommandContext(ctx, binary, "--version")
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || strings.TrimSpace(string(out)) != "codex-cli "+cliVersion {
		return ErrVersion
	}
	return nil
}

func supported(model string) bool {
	for _, m := range executionModels {
		if m.name == model {
			return true
		}
	}
	return false
}

// config/read exposes resolved overrides as well as values from config.toml.
// Codex omits a few tool switches here, so also verify both files byte for byte.
func (p *profile) checkEffective(ctx context.Context, s *server) error {
	if err := p.verify(); err != nil {
		return err
	}
	var reply struct{ Config map[string]any }
	if err := s.call(ctx, "config/read", obj{"cwd": p.work}, &reply); err != nil {
		return err
	}
	cfg := reply.Config
	if cfg["model_catalog_json"] != nil || cfg["web_search"] != "disabled" {
		return fmt.Errorf("%w: catalog or search", ErrIsolation)
	}
	for _, k := range []string{"include_apps_instructions", "include_permissions_instructions", "include_collaboration_mode_instructions", "include_environment_context"} {
		if cfg[k] != false {
			return fmt.Errorf("%w: %s", ErrIsolation, k)
		}
	}
	skills, _ := cfg["skills"].(map[string]any)
	if skills["include_instructions"] != false {
		return fmt.Errorf("%w: skills", ErrIsolation)
	}
	if servers, _ := cfg["mcp_servers"].(map[string]any); len(servers) > 0 {
		return fmt.Errorf("%w: MCP servers", ErrIsolation)
	}
	features, _ := cfg["features"].(map[string]any)
	for _, key := range strings.Fields(disabledFeatures + " hooks") {
		if features[key] != false {
			return fmt.Errorf("%w: feature %s", ErrIsolation, key)
		}
	}
	multi, _ := features["multi_agent_v2"].(map[string]any)
	if multi["enabled"] != false || multi["disable_native_tools"] != true {
		return fmt.Errorf("%w: agent tools", ErrIsolation)
	}
	return nil
}
