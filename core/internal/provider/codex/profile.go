package codex

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
	shared "github.com/acentricai/projects/core/internal/provider/internal/session"
)

// cliVersion is a variable only for the test that opens a session with two versions.
var cliVersion = provider.CodexVersion

var (
	ErrProfileBusy  = provider.ErrProfileBusy
	ErrUnknownModel = fmt.Errorf("codex: model outside the tested execution catalog: %w", provider.ErrModel)
	ErrVersion      = errors.New("codex: requires codex-cli " + provider.CodexVersion)
)

// Execution metadata from models-manager/models.json of openai/codex. Tool selection
// depends on the release. Repeat the wire tests before you change CodexVersion.
// This is deliberately separate from subscription entitlement and discovery.
var executionModels = []executionModel{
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

type executionModel struct {
	name, effort string
	window       int
	updates      bool
}

func catalogJSON() ([]byte, error) {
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
	}
	return json.Marshal(obj{"models": models})
}

// disabledFeatures is a variable only for the test that changes the version.
var disabledFeatures = "shell_tool view_image sleep_tool deferred_executor code_mode code_mode_only search_tool request_permissions_tool config_tools multi_agent apps tool_search tool_suggest image_generation plugins send_message_to_user_async goals token_budget current_time_reminder"

// configuration must not name the version of Codex. See versions.go.
func configuration() []byte {
	var b strings.Builder
	b.WriteString(`# Managed by Core for Codex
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
	for _, name := range strings.Fields(disabledFeatures) {
		fmt.Fprintf(&b, "features.%s = false\n", name)
	}
	return []byte(b.String())
}

type profile struct {
	home, work, config, catalog, index string
	settings, models                   []byte
	unlock                             func() error
	mu                                 sync.Mutex
	state                              state
}
type state struct {
	Owner    string
	Identity string `json:",omitempty"`
	Policy   policy
	Previous *policy `json:",omitempty"` // Only while the files change from it to Policy.
	Threads  map[string]binding
}

// policy has the digests of the files that Core wrote into the profile. An empty
// one stands for a file that does not exist yet.
type policy struct{ Config, Catalog string }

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
	FirstRun     bool   `json:",omitempty"`
	checkpoint.Record
}

func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// Use a single writer for the native profile, including credential refresh,
// thread metadata and our commit markers.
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
	p := &profile{home: root, work: shared.Work(root), config: filepath.Join(root, "config.toml"),
		catalog: filepath.Join(shared.Dir(root), "models.json"), index: filepath.Join(shared.Dir(root), "sessions.json"), settings: configuration()}
	if p.models, err = catalogJSON(); err != nil {
		return nil, err
	}
	if p.unlock, err = shared.Lock(root); err != nil {
		return nil, err
	}
	if err := p.prepare(digest([]byte(backend + "\x00" + account))); err != nil {
		return nil, errors.Join(err, p.unlock())
	}
	return p, nil
}

func (p *profile) prepare(owner string) error {
	data, err := os.ReadFile(p.index)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// Never take over an existing Codex configuration.
		if found, err := p.files(); err != nil || found != (policy{}) {
			return errors.Join(fmt.Errorf("%w: files without a session index", ErrIsolation), err)
		}
		p.state = state{Owner: owner, Threads: map[string]binding{}}
	case err != nil:
		return err
	case checkpoint.Decode(p.index, data, &p.state) != nil || p.state.Owner != owner || p.state.Threads == nil || p.state.Identity != "" && len(p.state.Identity) != 64:
		return fmt.Errorf("%w: incompatible session index", ErrIsolation)
	}
	for key, record := range p.state.Threads {
		if record.ReturnSource != "" && (record.ReturnSource == record.Thread || record.Interrupted == nil || record.LastTurn == "" || record.LastCommitted == nil) {
			return ErrIsolation
		}
		if record.AutoCompactAt < 0 || len(key) != 64 || record.Thread == "" || len(record.Config) != 64 || !record.Valid() || (record.FirstRun && (record.Interrupted == nil || record.LastTurn != "" || record.LastCommitted != nil)) {
			return fmt.Errorf("%w: invalid session binding", ErrIsolation)
		}
	}
	return p.install()
}

// install writes the configuration and the catalog of this version. It only
// replaces what a version of Core has written, never a file that somebody has
// changed or removed. It knows them by the digests in the index and not by a list
// of versions, so that an older Core accepts the files of a newer one. The index
// names the old and the new files in between, so any version can continue after a
// stop at any point. The caller holds the lock and has not started Codex yet.
func (p *profile) install() error {
	found, err := p.files()
	if err != nil {
		return err
	}
	known := []policy{p.state.Policy}
	if p.state.Previous != nil {
		known = append(known, *p.state.Previous)
	}
	if !slices.ContainsFunc(known, func(k policy) bool { return k.Config == found.Config }) {
		return fmt.Errorf("%w: changed %s", ErrIsolation, filepath.Base(p.config))
	}
	if !slices.ContainsFunc(known, func(k policy) bool { return k.Catalog == found.Catalog }) {
		return fmt.Errorf("%w: changed %s", ErrIsolation, filepath.Base(p.catalog))
	}
	want := policy{Config: digest(p.settings), Catalog: digest(p.models)}
	if found != want {
		p.state.Policy, p.state.Previous = want, &found
		if err := p.save(); err != nil {
			return err
		}
		if err := checkpoint.WriteBytes(p.catalog, p.models); err != nil {
			return err
		}
		fault.Point("provider/profile/between-files")
		if err := checkpoint.WriteBytes(p.config, p.settings); err != nil {
			return err
		}
		fault.Point("provider/profile/after-files")
	}
	if p.state.Policy != want || p.state.Previous != nil {
		p.state.Policy, p.state.Previous = want, nil
		return p.save()
	}
	return nil
}

func (p *profile) files() (found policy, err error) {
	for _, f := range []struct {
		path   string
		digest *string
	}{{p.config, &found.Config}, {p.catalog, &found.Catalog}} {
		st, err := os.Lstat(f.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !st.Mode().IsRegular() {
			return found, fmt.Errorf("%w: invalid %s", ErrIsolation, filepath.Base(f.path))
		}
		data, err := os.ReadFile(f.path)
		if err != nil {
			return found, err
		}
		*f.digest = digest(data)
	}
	return found, nil
}

func (p *profile) verify() error {
	if st, err := os.Lstat(p.work); err != nil || !st.IsDir() {
		return fmt.Errorf("%w: invalid working directory", ErrIsolation)
	}
	found, err := p.files()
	if err != nil {
		return err
	}
	if found != (policy{Config: digest(p.settings), Catalog: digest(p.models)}) {
		return fmt.Errorf("%w: changed profile files", ErrIsolation)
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
