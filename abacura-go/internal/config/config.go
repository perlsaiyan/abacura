package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/pelletier/go-toml/v2"
)

// Clone returns a shallow-safe copy of Config without copying its internal mutex.
func (c *Config) Clone() *Config {
	if c == nil {
		return DefaultConfig()
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	cp := &Config{
		FilePath: c.FilePath,
		Global:   c.Global,
		AI:       c.AI,
		MCP:      c.MCP,
		Sessions: make(map[string]SessionConfig, len(c.Sessions)),
	}
	for k, v := range c.Sessions {
		cp.Sessions[k] = v
	}
	return cp
}

// AutonomyMode controls what actions AI/MCP may perform on a session.
type AutonomyMode string

const (
	AutonomyReadOnly   AutonomyMode = "read-only"
	AutonomyConfirm    AutonomyMode = "confirm"
	AutonomyAutonomous AutonomyMode = "autonomous"
)

// Config is the root configuration loaded from ~/.config/abacura/config.toml.
type Config struct {
	mu       sync.RWMutex
	FilePath string

	Global   GlobalConfig             `toml:"global"`
	AI       AIConfig                 `toml:"ai"`
	MCP      MCPConfig                `toml:"mcp"`
	Sessions map[string]SessionConfig `toml:"sessions"`
}

// GlobalConfig holds client-wide defaults.
type GlobalConfig struct {
	CommandChar      string   `toml:"command_char"`
	DataDir          string   `toml:"data_dir"`
	LogDir           string   `toml:"log_dir"`
	ScriptDirs       []string `toml:"script_dirs"`
	SoundDir         string   `toml:"sound_dir"`
	SoundPlayer      string   `toml:"sound_player"`
	RingSize         int      `toml:"ring_size"`
	ScrollbackLines  int      `toml:"scrollback_lines"`
	GraphicsProtocol string   `toml:"graphics_protocol"` // auto, kitty, sixel, halfblock, none
	Theme            string   `toml:"theme"`
	CheckUpdates     *bool    `toml:"check_updates,omitempty"`
}

// CheckUpdatesEnabled reports whether automatic startup GitHub release checks are enabled (default true).
func (g GlobalConfig) CheckUpdatesEnabled() bool {
	if g.CheckUpdates == nil {
		return true
	}
	return *g.CheckUpdates
}

// AIConfig configures LLM providers and routing (used in Phase 3, stored cleanly from Day 1).
type AIConfig struct {
	Enabled   bool                       `toml:"enabled"`
	Routing   AIRoutingConfig            `toml:"routing"`
	Providers map[string]AIProviderEntry `toml:"providers"`
}

type AIRoutingConfig struct {
	ChatModel   string `toml:"chat_model"`
	AgentModel  string `toml:"agent_model"`
	DigestModel string `toml:"digest_model"`
	AuthorModel string `toml:"author_model"`
}

type AIProviderEntry struct {
	Kind      string `toml:"kind"` // anthropic, gemini, openai
	BaseURL   string `toml:"base_url"`
	APIKeyEnv string `toml:"api_key_env"`
	Model     string `toml:"model"`
}

// MCPConfig controls the optional local Streamable HTTP MCP server.
type MCPConfig struct {
	Enabled   bool   `toml:"enabled"`
	BindAddr  string `toml:"bind_addr"` // strictly 127.0.0.1:<port>
	AuthToken string `toml:"auth_token"`
}

// SessionConfig defines a named MUD session profile.
type SessionConfig struct {
	Host            string       `toml:"host"`
	Port            int          `toml:"port"`
	TLS             bool         `toml:"tls"`
	TLSInsecure     bool         `toml:"tls_insecure"`
	MUD             string       `toml:"mud"` // "generic" or "kallisti"
	AccountName     string       `toml:"account_name"`
	CharacterName   string       `toml:"character_name"`
	PasswordEnv     string       `toml:"password_env"`
	PasswordCmd     string       `toml:"password_cmd"`
	CommandChar     string       `toml:"command_char"`
	UseGA           bool         `toml:"use_ga"`
	AutoConnect      bool         `toml:"auto_connect"`
	AutoReconnect    bool         `toml:"auto_reconnect"`
	KeepaliveSeconds int          `toml:"keepalive_seconds"` // idle keepalive interval in seconds (0 = default 300s, <0 = disabled)
	KeepaliveCommand string       `toml:"keepalive_command"` // optional command ("" = silent newline)
	GMCPPackages     []string     `toml:"gmcp_packages"`
	Scripts         []string     `toml:"scripts"`
	RingSize        int          `toml:"ring_size"`
	LogDir          string       `toml:"log_dir"`
	Autonomy        AutonomyMode `toml:"autonomy"`
	RateLimitPerSec float64      `toml:"rate_limit_per_sec"`
	BlockedCommands []string     `toml:"blocked_commands"`
}

// DefaultConfig returns sensible XDG-based defaults.
func DefaultConfig() *Config {
	dataDir := defaultXDGDir("XDG_DATA_HOME", filepath.Join(".local", "share"), "abacura")
	cfgDir := defaultXDGDir("XDG_CONFIG_HOME", ".config", "abacura")

	return &Config{
		FilePath: filepath.Join(cfgDir, "config.toml"),
		Global: GlobalConfig{
			CommandChar:      "#",
			DataDir:          dataDir,
			LogDir:           filepath.Join(dataDir, "logs"),
			ScriptDirs:       []string{filepath.Join(cfgDir, "scripts")},
			RingSize:         100000,
			ScrollbackLines:  10000,
			GraphicsProtocol: "auto",
			Theme:            "mocha",
		},
		MCP: MCPConfig{
			Enabled:  false,
			BindAddr: "127.0.0.1:7331",
		},
		AI: AIConfig{
			Enabled:   false,
			Providers: map[string]AIProviderEntry{},
		},
		Sessions: map[string]SessionConfig{},
	}
}

func defaultXDGDir(envVar, fallbackRel, appName string) string {
	if v := os.Getenv(envVar); v != "" {
		return filepath.Join(v, appName)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "." + appName
	}
	return filepath.Join(home, fallbackRel, appName)
}

// ExpandPath expands a leading ~ and environment variables.
func ExpandPath(p string) string {
	if p == "" {
		return ""
	}
	p = os.ExpandEnv(p)
	if strings.HasPrefix(p, "~/") || p == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// Load reads a TOML config file (and optional sibling `.env` file for secrets like MUD_PASSWORD),
// falling back to defaults if the config file does not exist.
func Load(path string) (*Config, error) {
	cfg := DefaultConfig()
	if path != "" {
		cfg.FilePath = ExpandPath(path)
	}

	// Load optional ~/.config/abacura/.env without overwriting existing shell env vars.
	loadDotEnv(filepath.Join(filepath.Dir(cfg.FilePath), ".env"))

	raw, err := os.ReadFile(cfg.FilePath)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return nil, fmt.Errorf("read config %s: %w", cfg.FilePath, err)
	}

	if err := toml.Unmarshal(raw, cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", cfg.FilePath, err)
	}

	cfg.normalize()
	return cfg, nil
}

// Save writes the current Config to c.FilePath with 0600 permissions.
func (c *Config) Save() error {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if err := os.MkdirAll(filepath.Dir(c.FilePath), 0o700); err != nil {
		return err
	}
	data, err := toml.Marshal(c)
	if err != nil {
		return err
	}
	return os.WriteFile(c.FilePath, data, 0o600)
}

// SaveSession upserts a named session into config and persists config.toml.
func (c *Config) SaveSession(name string, sc SessionConfig) error {
	c.mu.Lock()
	if c.Sessions == nil {
		c.Sessions = make(map[string]SessionConfig)
	}
	c.Sessions[name] = sc
	c.mu.Unlock()
	return c.Save()
}

// DeleteSession removes a named session from config and persists config.toml.
func (c *Config) DeleteSession(name string) error {
	c.mu.Lock()
	delete(c.Sessions, name)
	c.mu.Unlock()
	return c.Save()
}

// DotEnvPath returns the sibling `.env` path next to config.toml (0600 secrets file).
func (c *Config) DotEnvPath() string {
	return filepath.Join(filepath.Dir(c.FilePath), ".env")
}

// SaveSecret updates or appends KEY=VALUE in the sibling `.env` file (chmod 0600)
// and updates the current process environment immediately.
func (c *Config) SaveSecret(key, value string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return fmt.Errorf("empty secret key")
	}
	envPath := c.DotEnvPath()
	if err := os.MkdirAll(filepath.Dir(envPath), 0o700); err != nil {
		return err
	}

	var lines []string
	if raw, err := os.ReadFile(envPath); err == nil {
		lines = strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	}

	// Quote value safely if it contains spaces or special chars.
	escaped := strings.ReplaceAll(value, `"`, `\"`)
	entry := fmt.Sprintf(`%s="%s"`, key, escaped)
	replaced := false
	for i, line := range lines {
		t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "export "))
		if k, _, ok := strings.Cut(t, "="); ok && strings.TrimSpace(k) == key {
			lines[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		lines = append(lines, entry)
	}

	out := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(envPath, []byte(out), 0o600); err != nil {
		return err
	}
	return os.Setenv(key, value)
}

func loadDotEnv(path string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		v = strings.Trim(v, `"'`)
		if k != "" && os.Getenv(k) == "" {
			_ = os.Setenv(k, v)
		}
	}
}

// Reload re-reads the config file in place safely.
func (c *Config) Reload() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	fresh := DefaultConfig()
	fresh.FilePath = c.FilePath

	raw, err := os.ReadFile(c.FilePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("reload config %s: %w", c.FilePath, err)
	}
	if err := toml.Unmarshal(raw, fresh); err != nil {
		return fmt.Errorf("parse config %s: %w", c.FilePath, err)
	}
	fresh.normalize()

	c.Global = fresh.Global
	c.AI = fresh.AI
	c.MCP = fresh.MCP
	c.Sessions = fresh.Sessions
	return nil
}

func (c *Config) normalize() {
	if c.Global.CommandChar == "" {
		c.Global.CommandChar = "#"
	}
	if c.Global.RingSize <= 0 {
		c.Global.RingSize = 100000
	}
	if c.Global.ScrollbackLines <= 0 {
		c.Global.ScrollbackLines = 10000
	}
	c.Global.DataDir = ExpandPath(c.Global.DataDir)
	c.Global.LogDir = ExpandPath(c.Global.LogDir)
	c.Global.SoundDir = ExpandPath(c.Global.SoundDir)
	for i, d := range c.Global.ScriptDirs {
		c.Global.ScriptDirs[i] = ExpandPath(d)
	}
	if c.Sessions == nil {
		c.Sessions = map[string]SessionConfig{}
	}
	for name, sc := range c.Sessions {
		if sc.CommandChar == "" {
			sc.CommandChar = c.Global.CommandChar
		}
		if sc.MUD == "" {
			sc.MUD = "generic"
		}
		if sc.RingSize <= 0 {
			sc.RingSize = c.Global.RingSize
		}
		if sc.LogDir == "" {
			sc.LogDir = filepath.Join(c.Global.LogDir, name)
		} else {
			sc.LogDir = ExpandPath(sc.LogDir)
		}
		if sc.Autonomy == "" {
			sc.Autonomy = AutonomyReadOnly
		}
		if sc.RateLimitPerSec <= 0 {
			sc.RateLimitPerSec = 5.0
		}
		if sc.KeepaliveSeconds == 0 {
			sc.KeepaliveSeconds = 300
		}
		c.Sessions[name] = sc
	}
}

// Session returns the merged SessionConfig for a named session (and whether it was defined in config).
func (c *Config) Session(name string) (SessionConfig, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if sc, ok := c.Sessions[name]; ok {
		return sc, true
	}
	return SessionConfig{
		MUD:              "generic",
		CommandChar:      c.Global.CommandChar,
		RingSize:         c.Global.RingSize,
		LogDir:           filepath.Join(c.Global.LogDir, name),
		Autonomy:         AutonomyReadOnly,
		KeepaliveSeconds: 300,
		RateLimitPerSec: 5.0,
	}, false
}

// AutoConnectSessions returns sorted session names marked auto_connect = true.
func (c *Config) AutoConnectSessions() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var names []string
	for name, sc := range c.Sessions {
		if sc.AutoConnect && sc.Host != "" && sc.Port > 0 {
			names = append(names, name)
		}
	}
	return names
}

// DBPath returns the path to the unified SQLite database.
func (c *Config) DBPath() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return filepath.Join(c.Global.DataDir, "abacura.db")
}
