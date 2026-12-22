package tui

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
	"github.com/perlsaiyan/abacura/abacura-go/internal/engine"
	"github.com/perlsaiyan/abacura/abacura-go/internal/migrate"
)

type settingsTab int

const (
	tabSessions settingsTab = iota
	tabAIMCP
	tabGeneral
)

type fieldKind int

const (
	fieldText fieldKind = iota
	fieldSecret
	fieldBool
	fieldChoice
)

type formField struct {
	key     string
	label   string
	kind    fieldKind
	input   textinput.Model
	boolVal bool
	choices []string
	choiceI int
	hint    string
}

func newTextField(key, label, value, placeholder, hint string) formField {
	ti := textinput.New()
	ti.Prompt = ""
	ti.Placeholder = placeholder
	ti.SetValue(value)
	ti.SetWidth(36)
	return formField{key: key, label: label, kind: fieldText, input: ti, hint: hint}
}

func newSecretField(key, label, placeholder, hint string) formField {
	ti := textinput.New()
	ti.Prompt = ""
	ti.Placeholder = placeholder
	ti.EchoMode = textinput.EchoPassword
	ti.EchoCharacter = '•'
	ti.SetWidth(36)
	return formField{key: key, label: label, kind: fieldSecret, input: ti, hint: hint}
}

func newBoolField(key, label string, val bool, hint string) formField {
	return formField{key: key, label: label, kind: fieldBool, boolVal: val, hint: hint}
}

func newChoiceField(key, label string, choices []string, current, hint string) formField {
	idx := 0
	for i, c := range choices {
		if strings.EqualFold(c, current) {
			idx = i
			break
		}
	}
	return formField{key: key, label: label, kind: fieldChoice, choices: choices, choiceI: idx, hint: hint}
}

func (f *formField) value() string {
	switch f.kind {
	case fieldBool:
		if f.boolVal {
			return "true"
		}
		return "false"
	case fieldChoice:
		if len(f.choices) == 0 {
			return ""
		}
		return f.choices[f.choiceI]
	default:
		return strings.TrimSpace(f.input.Value())
	}
}

func (f *formField) cycle(delta int) {
	switch f.kind {
	case fieldBool:
		f.boolVal = !f.boolVal
	case fieldChoice:
		if len(f.choices) > 0 {
			f.choiceI = (f.choiceI + delta + len(f.choices)) % len(f.choices)
		}
	}
}

// SettingsModal provides a full zero-file-editing in-TUI configuration wizard (F9 / #setup).
type SettingsModal struct {
	mgr    *engine.Manager
	styles Styles

	activeTab settingsTab
	focusIdx  int

	// Tab 1: Sessions list & selected profile
	sessionList []string // ["+ New Session", saved1, saved2, ...]
	sessionIdx  int

	fields []formField
	status string
	isErr  bool
}

func NewSettingsModal(mgr *engine.Manager, styles Styles) *SettingsModal {
	sm := &SettingsModal{
		mgr:       mgr,
		styles:    styles,
		activeTab: tabSessions,
	}
	sm.refreshSessionList("")
	sm.buildFields()
	return sm
}

func (sm *SettingsModal) refreshSessionList(selectName string) {
	names := make([]string, 0, len(sm.mgr.Config.Sessions))
	for name := range sm.mgr.Config.Sessions {
		names = append(names, name)
	}
	sort.Strings(names)
	sm.sessionList = append([]string{"+ New Session"}, names...)
	sm.sessionIdx = 0
	if selectName != "" {
		for i, n := range sm.sessionList {
			if n == selectName {
				sm.sessionIdx = i
				break
			}
		}
	} else if len(sm.sessionList) > 1 {
		// Default to first existing session if any exist.
		sm.sessionIdx = 1
	}
}

func (sm *SettingsModal) buildFields() {
	sm.focusIdx = 0
	switch sm.activeTab {
	case tabSessions:
		sm.buildSessionFields()
	case tabAIMCP:
		sm.buildAIMCPFields()
	case tabGeneral:
		sm.buildGeneralFields()
	}
	sm.focusCurrent()
}

func (sm *SettingsModal) buildSessionFields() {
	var name string
	sc := config.SessionConfig{
		Host:            "kallistimud.com",
		Port:            4000,
		MUD:             "kallisti",
		UseGA:           true,
		AutoReconnect:   true,
		Autonomy:        config.AutonomyReadOnly,
		RateLimitPerSec: 5.0,
	}
	if sm.sessionIdx > 0 && sm.sessionIdx < len(sm.sessionList) {
		name = sm.sessionList[sm.sessionIdx]
		if existing, ok := sm.mgr.Config.Session(name); ok {
			sc = existing
		}
	}

	pwHint := "saved safely to ~/.config/abacura/.env (0600)"
	pwPlaceholder := "enter password (optional)"
	envKey := sc.PasswordEnv
	if envKey == "" && name != "" {
		envKey = sessionPasswordEnvKey(name)
	}
	if envKey != "" && os.Getenv(envKey) != "" {
		pwPlaceholder = "(stored in .env — leave blank to keep)"
	}

	sm.fields = []formField{
		newTextField("name", "Session Name", name, "e.g. kensho, alt, test", "profile key used with #connect <name>"),
		newTextField("host", "Host", sc.Host, "kallistimud.com", "hostname or IP address"),
		newTextField("port", "Port", strconv.Itoa(sc.Port), "4000", "TCP port"),
		newBoolField("tls", "Use TLS/SSL", sc.TLS, "Space/←/→ to toggle"),
		newChoiceField("mud", "MUD Profile", []string{"kallisti", "generic"}, sc.MUD, "Space/←/→ to switch adapter"),
		newTextField("account", "Account Name", sc.AccountName, "account login name", "used for auto-login"),
		newTextField("character", "Character Name", sc.CharacterName, "character name", "auto-selected at menu"),
		newSecretField("password", "Password", pwPlaceholder, pwHint),
		newTextField("password_cmd", "Password Cmd", sc.PasswordCmd, "optional: pass mud/kallisti", "overrides .env password if set"),
		newBoolField("auto_connect", "Auto-Connect", sc.AutoConnect, "connect automatically with --start-all"),
		newBoolField("auto_reconnect", "Auto-Reconnect", sc.AutoReconnect, "reconnect automatically on drop"),
		newChoiceField("autonomy", "AI Autonomy", []string{"read-only", "confirm", "autonomous"}, string(sc.Autonomy), "controls AI & MCP command permissions"),
	}
}

func (sm *SettingsModal) buildAIMCPFields() {
	cfg := sm.mgr.Config
	kind := "anthropic"
	model := "claude-sonnet-4-20250514"
	baseURL := ""
	apiKeyEnv := "ANTHROPIC_API_KEY"
	for _, entry := range cfg.AI.Providers {
		kind = entry.Kind
		model = entry.Model
		baseURL = entry.BaseURL
		if entry.APIKeyEnv != "" {
			apiKeyEnv = entry.APIKeyEnv
		}
		break
	}
	keyPlaceholder := "paste API key (saved to .env 0600)"
	if apiKeyEnv != "" && os.Getenv(apiKeyEnv) != "" {
		keyPlaceholder = fmt.Sprintf("(%s set — leave blank to keep)", apiKeyEnv)
	}

	sm.fields = []formField{
		newBoolField("ai_enabled", "Enable AI Copilot", cfg.AI.Enabled || len(sm.mgr.AI.Router.ProviderNames()) > 0, "Space/←/→ to toggle"),
		newChoiceField("ai_kind", "AI Provider", []string{"anthropic", "gemini", "openai", "ollama"}, kind, "Space/←/→ to pick provider"),
		newTextField("ai_model", "Model Name", model, "claude-sonnet-4-20250514 / gemini-2.5-flash / llama3.2", "model identifier"),
		newTextField("ai_base_url", "Custom Base URL", baseURL, "blank for default (or http://127.0.0.1:11434/v1)", "for Ollama / OpenRouter / proxies"),
		newSecretField("ai_api_key", "API Key", keyPlaceholder, "stored in ~/.config/abacura/.env (never config.toml)"),
		newBoolField("mcp_enabled", "Enable Local MCP", cfg.MCP.Enabled, "starts 127.0.0.1 MCP server on launch"),
		newTextField("mcp_bind", "MCP Bind Addr", cfg.MCP.BindAddr, "127.0.0.1:7331", "must stay loopback (127.0.0.1)"),
		newSecretField("mcp_token", "MCP Auth Token", "(optional bearer token)", "leave blank for no bearer auth"),
	}
}

func (sm *SettingsModal) buildGeneralFields() {
	g := sm.mgr.Config.Global
	activeTheme, _ := ResolveTheme(g.Theme)
	sm.fields = []formField{
		newChoiceField("theme", "Color Theme", ThemeNames(), activeTheme.Name, "TUI palette (mocha=Catppuccin Mocha, terminal=inherit)"),
		newTextField("cmd_char", "Command Char", g.CommandChar, "#", "prefix for client commands"),
		newChoiceField("graphics", "Graphics Mode", []string{"auto", "kitty", "sixel", "halfblock", "none"}, g.GraphicsProtocol, "terminal image protocol for maps/#image"),
		newTextField("scrollback", "Scrollback Lines", strconv.Itoa(g.ScrollbackLines), "10000", "in-memory lines per session"),
		newTextField("sound_dir", "Sound Dir (MSP)", g.SoundDir, "~/sounds", "directory for !!SOUND(...) files"),
		newTextField("sound_player", "Sound Player", g.SoundPlayer, "auto (paplay/aplay/afplay)", "optional explicit audio CLI"),
		newTextField("imp_cfg", "Import ~/.abacura", "", "~/.abacura", "optional: legacy Python config to import"),
		newTextField("imp_world", "Import world.db", "", "~/path/to/world.db", "optional: legacy Kallisti SQLite map"),
		newTextField("imp_locs", "Import locations.toml", "", "~/path/to/locations.toml", "optional: legacy bookmarks file"),
	}
}

func (sm *SettingsModal) focusCurrent() {
	for i := range sm.fields {
		if sm.fields[i].kind == fieldText || sm.fields[i].kind == fieldSecret {
			if i == sm.focusIdx {
				sm.fields[i].input.Focus()
			} else {
				sm.fields[i].input.Blur()
			}
		}
	}
}

// Update handles keyboard & mouse input inside the Settings modal.
// Returns (closed, connectSessionName, cmd).
func (sm *SettingsModal) Update(msg tea.Msg) (closed bool, connectSession string, cmd tea.Cmd) {
	switch msg := msg.(type) {
	case tea.MouseClickMsg:
		mouse := msg.Mouse()
		if mouse.Button == tea.MouseLeft && mouse.Y == 2 {
			// Clickable modal section tabs on row 2.
			switch {
			case mouse.X < 20:
				sm.switchTab(tabSessions)
			case mouse.X < 38:
				sm.switchTab(tabAIMCP)
			case mouse.X < 60:
				sm.switchTab(tabGeneral)
			}
		}
		return false, "", nil

	case tea.KeyPressMsg:
		key := msg.String()
		switch key {
		case "esc", "f9":
			return true, "", nil

		case "alt+1":
			sm.switchTab(tabSessions)
			return false, "", nil
		case "alt+2":
			sm.switchTab(tabAIMCP)
			return false, "", nil
		case "alt+3":
			sm.switchTab(tabGeneral)
			return false, "", nil

		case "ctrl+left":
			sm.switchTab((sm.activeTab + 2) % 3)
			return false, "", nil
		case "ctrl+right":
			sm.switchTab((sm.activeTab + 1) % 3)
			return false, "", nil

		case "alt+up":
			if sm.activeTab == tabSessions && len(sm.sessionList) > 0 {
				sm.sessionIdx = (sm.sessionIdx - 1 + len(sm.sessionList)) % len(sm.sessionList)
				sm.buildFields()
			}
			return false, "", nil
		case "alt+down":
			if sm.activeTab == tabSessions && len(sm.sessionList) > 0 {
				sm.sessionIdx = (sm.sessionIdx + 1) % len(sm.sessionList)
				sm.buildFields()
			}
			return false, "", nil

		case "tab", "down":
			if len(sm.fields) > 0 {
				sm.focusIdx = (sm.focusIdx + 1) % len(sm.fields)
				sm.focusCurrent()
			}
			return false, "", nil

		case "shift+tab", "up":
			if len(sm.fields) > 0 {
				sm.focusIdx = (sm.focusIdx - 1 + len(sm.fields)) % len(sm.fields)
				sm.focusCurrent()
			}
			return false, "", nil

		case "ctrl+s":
			sm.saveCurrentTab()
			return false, "", nil

		case "f2", "ctrl+g":
			if sm.activeTab == tabSessions {
				if savedName := sm.saveSessionForm(); savedName != "" {
					return true, savedName, nil
				}
			}
			return false, "", nil

		case "ctrl+d":
			if sm.activeTab == tabSessions && sm.sessionIdx > 0 && sm.sessionIdx < len(sm.sessionList) {
				delName := sm.sessionList[sm.sessionIdx]
				if err := sm.mgr.Config.DeleteSession(delName); err != nil {
					sm.setStatus("Delete failed: "+err.Error(), true)
				} else {
					sm.refreshSessionList("")
					sm.buildFields()
					sm.setStatus(fmt.Sprintf("Deleted session %q.", delName), false)
				}
			}
			return false, "", nil

		case "enter":
			if sm.focusIdx < len(sm.fields) {
				f := &sm.fields[sm.focusIdx]
				if f.kind == fieldBool || f.kind == fieldChoice {
					f.cycle(1)
					return false, "", nil
				}
				// Move to next field, or save on the final field.
				if sm.focusIdx+1 < len(sm.fields) {
					sm.focusIdx++
					sm.focusCurrent()
				} else {
					sm.saveCurrentTab()
				}
			}
			return false, "", nil

		case " ", "left", "right":
			if sm.focusIdx < len(sm.fields) {
				f := &sm.fields[sm.focusIdx]
				if f.kind == fieldBool || f.kind == fieldChoice {
					delta := 1
					if key == "left" {
						delta = -1
					}
					f.cycle(delta)
					sm.applyChoiceDefaults(f)
					return false, "", nil
				}
			}
		}

		// Forward typing to active text/secret input.
		if sm.focusIdx >= 0 && sm.focusIdx < len(sm.fields) {
			f := &sm.fields[sm.focusIdx]
			if f.kind == fieldText || f.kind == fieldSecret {
				f.input, cmd = f.input.Update(msg)
				return false, "", cmd
			}
		}
	}
	return false, "", nil
}

func (sm *SettingsModal) applyChoiceDefaults(f *formField) {
	if f.key != "ai_kind" {
		return
	}
	// Auto-suggest sensible default model & base URL when switching AI provider preset.
	switch f.value() {
	case "anthropic":
		sm.setFieldText("ai_model", "claude-sonnet-4-20250514")
		sm.setFieldText("ai_base_url", "")
	case "gemini":
		sm.setFieldText("ai_model", "gemini-2.5-flash")
		sm.setFieldText("ai_base_url", "")
	case "openai":
		sm.setFieldText("ai_model", "gpt-4o-mini")
		sm.setFieldText("ai_base_url", "")
	case "ollama":
		sm.setFieldText("ai_model", "llama3.2")
		sm.setFieldText("ai_base_url", "http://127.0.0.1:11434/v1")
	}
}

func (sm *SettingsModal) setFieldText(key, val string) {
	for i := range sm.fields {
		if sm.fields[i].key == key {
			sm.fields[i].input.SetValue(val)
			return
		}
	}
}

func (sm *SettingsModal) fieldVal(key string) string {
	for i := range sm.fields {
		if sm.fields[i].key == key {
			return sm.fields[i].value()
		}
	}
	return ""
}

func (sm *SettingsModal) fieldBool(key string) bool {
	for i := range sm.fields {
		if sm.fields[i].key == key {
			return sm.fields[i].boolVal
		}
	}
	return false
}

func (sm *SettingsModal) switchTab(tab settingsTab) {
	sm.activeTab = tab
	sm.status = ""
	sm.isErr = false
	if tab == tabSessions {
		sm.refreshSessionList("")
	}
	sm.buildFields()
}

func (sm *SettingsModal) setStatus(msg string, isErr bool) {
	sm.status = msg
	sm.isErr = isErr
}

func (sm *SettingsModal) saveCurrentTab() {
	switch sm.activeTab {
	case tabSessions:
		sm.saveSessionForm()
	case tabAIMCP:
		sm.saveAIMCPForm()
	case tabGeneral:
		sm.saveGeneralForm()
	}
}

func (sm *SettingsModal) saveSessionForm() string {
	name := strings.TrimSpace(sm.fieldVal("name"))
	host := strings.TrimSpace(sm.fieldVal("host"))
	portStr := strings.TrimSpace(sm.fieldVal("port"))
	if name == "" || host == "" {
		sm.setStatus("Session Name and Host are required.", true)
		return ""
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		sm.setStatus("Port must be a number between 1 and 65535.", true)
		return ""
	}

	sc, _ := sm.mgr.Config.Session(name)
	sc.Host = host
	sc.Port = port
	sc.TLS = sm.fieldBool("tls")
	sc.MUD = sm.fieldVal("mud")
	sc.AccountName = sm.fieldVal("account")
	sc.CharacterName = sm.fieldVal("character")
	sc.PasswordCmd = sm.fieldVal("password_cmd")
	sc.AutoConnect = sm.fieldBool("auto_connect")
	sc.AutoReconnect = sm.fieldBool("auto_reconnect")
	sc.Autonomy = config.AutonomyMode(sm.fieldVal("autonomy"))
	sc.UseGA = true

	if pw := sm.fieldVal("password"); pw != "" {
		envKey := sc.PasswordEnv
		if envKey == "" {
			envKey = sessionPasswordEnvKey(name)
		}
		sc.PasswordEnv = envKey
		if err := sm.mgr.Config.SaveSecret(envKey, pw); err != nil {
			sm.setStatus("Failed saving password to .env: "+err.Error(), true)
			return ""
		}
	} else if sc.PasswordEnv == "" {
		sc.PasswordEnv = "MUD_PASSWORD"
	}

	if err := sm.mgr.Config.SaveSession(name, sc); err != nil {
		sm.setStatus("Save failed: "+err.Error(), true)
		return ""
	}
	if sm.mgr.AI != nil {
		sm.mgr.AI.Guardrails.ConfigureSession(name, sc.Autonomy, sc.RateLimitPerSec, sc.BlockedCommands)
	}
	sm.refreshSessionList(name)
	sm.buildFields()
	sm.setStatus(fmt.Sprintf("Saved session %q to %s (press F2 to Save & Connect!).", name, sm.mgr.Config.FilePath), false)
	return name
}

func (sm *SettingsModal) saveAIMCPForm() {
	cfg := sm.mgr.Config
	kind := sm.fieldVal("ai_kind")
	model := sm.fieldVal("ai_model")
	baseURL := sm.fieldVal("ai_base_url")
	apiKey := sm.fieldVal("ai_api_key")

	envKey := ""
	switch kind {
	case "anthropic":
		envKey = "ANTHROPIC_API_KEY"
	case "gemini":
		envKey = "GEMINI_API_KEY"
	case "openai":
		envKey = "OPENAI_API_KEY"
	case "ollama":
		kind = "openai"
		if baseURL == "" {
			baseURL = "http://127.0.0.1:11434/v1"
		}
	}

	if apiKey != "" && envKey != "" {
		if err := cfg.SaveSecret(envKey, apiKey); err != nil {
			sm.setStatus("Failed saving API key to .env: "+err.Error(), true)
			return
		}
	}

	cfg.AI.Enabled = sm.fieldBool("ai_enabled")
	if cfg.AI.Providers == nil {
		cfg.AI.Providers = make(map[string]config.AIProviderEntry)
	}
	if model != "" {
		cfg.AI.Providers["default"] = config.AIProviderEntry{
			Kind:      kind,
			BaseURL:   baseURL,
			APIKeyEnv: envKey,
			Model:     model,
		}
		cfg.AI.Routing = config.AIRoutingConfig{
			ChatModel:   "default",
			AgentModel:  "default",
			DigestModel: "default",
			AuthorModel: "default",
		}
	}

	cfg.MCP.Enabled = sm.fieldBool("mcp_enabled")
	if addr := sm.fieldVal("mcp_bind"); addr != "" {
		cfg.MCP.BindAddr = addr
	}
	if tok := sm.fieldVal("mcp_token"); tok != "" {
		cfg.MCP.AuthToken = tok
	}

	if err := cfg.Save(); err != nil {
		sm.setStatus("Save failed: "+err.Error(), true)
		return
	}
	sm.mgr.ReloadAI()
	sm.setStatus(fmt.Sprintf("Saved AI/MCP config and hot-reloaded AI router (providers: %s).", strings.Join(sm.mgr.AI.Router.ProviderNames(), ", ")), false)
}

func (sm *SettingsModal) saveGeneralForm() {
	cfg := sm.mgr.Config
	if th := sm.fieldVal("theme"); th != "" {
		cfg.Global.Theme = th
		if resolved, ok := ResolveTheme(th); ok {
			sm.styles = StylesForTheme(resolved)
		}
	}
	if ch := sm.fieldVal("cmd_char"); ch != "" {
		cfg.Global.CommandChar = ch
	}
	cfg.Global.GraphicsProtocol = sm.fieldVal("graphics")
	if n, err := strconv.Atoi(sm.fieldVal("scrollback")); err == nil && n >= 100 {
		cfg.Global.ScrollbackLines = n
	}
	cfg.Global.SoundDir = config.ExpandPath(sm.fieldVal("sound_dir"))
	cfg.Global.SoundPlayer = sm.fieldVal("sound_player")

	var notes []string
	if err := cfg.Save(); err != nil {
		sm.setStatus("Save failed: "+err.Error(), true)
		return
	}
	notes = append(notes, "Saved settings")

	if p := config.ExpandPath(sm.fieldVal("imp_cfg")); p != "" {
		n, err := migrate.ImportLegacyConfig(p, cfg)
		if err != nil {
			sm.setStatus("Import ~/.abacura failed: "+err.Error(), true)
			return
		}
		notes = append(notes, fmt.Sprintf("imported %d sessions", n))
	}
	if p := config.ExpandPath(sm.fieldVal("imp_world")); p != "" && sm.mgr.Store != nil {
		stats, err := migrate.ImportLegacyWorld(p, sm.mgr.Store, "kallisti")
		if err != nil {
			sm.setStatus("Import world.db failed: "+err.Error(), true)
			return
		}
		if w := sm.mgr.WorldFor("kallisti"); w != nil {
			_, _ = w.LoadFromDB()
		}
		notes = append(notes, fmt.Sprintf("imported %d rooms/%d exits", stats.Rooms, stats.Exits))
	}
	if p := config.ExpandPath(sm.fieldVal("imp_locs")); p != "" && sm.mgr.Store != nil {
		n, err := migrate.ImportLegacyLocations(p, sm.mgr.Store, "kallisti")
		if err != nil {
			sm.setStatus("Import locations.toml failed: "+err.Error(), true)
			return
		}
		if w := sm.mgr.WorldFor("kallisti"); w != nil {
			_, _ = w.LoadFromDB()
		}
		notes = append(notes, fmt.Sprintf("imported %d locations", n))
	}

	sm.setStatus(strings.Join(notes, " · "), false)
}

// View renders the full Settings & Session Manager modal cleanly within (width x height).
func (sm *SettingsModal) View(width, height int) tea.View {
	var b strings.Builder

	title := sm.styles.SidebarTitle.Render("Abacura Setup & Settings") + "  " +
		sm.styles.Muted.Render(sm.mgr.Config.FilePath)
	b.WriteString(title + "\n")

	// Section Tabs
	tabLabels := []string{"[Alt+1] Sessions", "[Alt+2] AI & MCP", "[Alt+3] General & Import"}
	var renderedTabs []string
	for i, lbl := range tabLabels {
		if settingsTab(i) == sm.activeTab {
			renderedTabs = append(renderedTabs, sm.styles.TabActive.Render(lbl))
		} else {
			renderedTabs = append(renderedTabs, sm.styles.TabInactive.Render(lbl))
		}
	}
	b.WriteString(strings.Join(renderedTabs, "  ") + "\n\n")

	// Body
	formStr := sm.renderForm(max(40, width-32))
	if sm.activeTab == tabSessions {
		var listB strings.Builder
		listB.WriteString(sm.styles.SidebarTitle.Render("Saved Profiles") + "\n")
		listB.WriteString(sm.styles.Muted.Render("(Alt+↑/↓ switch)") + "\n\n")
		for i, name := range sm.sessionList {
			if i == sm.sessionIdx {
				listB.WriteString(sm.styles.TabActive.Render("▸ "+truncate(name, 18)) + "\n")
			} else {
				listB.WriteString("  " + truncate(name, 18) + "\n")
			}
		}
		leftCol := sm.styles.PaneBorder.Width(24).Padding(0, 1).Render(listB.String())
		rightCol := lipgloss.NewStyle().Padding(0, 2).Render(formStr)
		b.WriteString(lipgloss.JoinHorizontal(lipgloss.Top, leftCol, rightCol))
	} else {
		b.WriteString(formStr)
	}

	b.WriteString("\n\n")
	if sm.status != "" {
		if sm.isErr {
			b.WriteString(sm.styles.Disconnected.Render("✗ "+sm.status) + "\n")
		} else {
			b.WriteString(sm.styles.Connected.Render("✓ "+sm.status) + "\n")
		}
	}

	footer := "Tab/↑↓:Field  Space/←→:Toggle  Ctrl+S:Save"
	if sm.activeTab == tabSessions {
		footer += "  F2:Save & Connect  Ctrl+D:Delete"
	}
	footer += "  Esc/F9:Close"
	b.WriteString(sm.styles.Muted.Render(footer))

	content := sm.styles.ModalBox.Width(width).Height(height).MaxHeight(height).Render(b.String())
	v := tea.NewView(content)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.WindowTitle = "Abacura Setup & Settings"
	return v
}

func (sm *SettingsModal) renderForm(maxW int) string {
	var b strings.Builder
	labelW := 22
	for i := range sm.fields {
		f := &sm.fields[i]
		focused := i == sm.focusIdx
		cursor := "  "
		lblStyle := sm.styles.Muted
		if focused {
			cursor = sm.styles.SidebarTitle.Render("▸ ")
			lblStyle = sm.styles.SidebarTitle
		}
		lbl := lblStyle.Render(fmt.Sprintf("%-*s", labelW, f.label+":"))

		var valStr string
		switch f.kind {
		case fieldBool:
			if f.boolVal {
				valStr = sm.styles.Connected.Render("[✓] Yes")
			} else {
				valStr = sm.styles.Muted.Render("[ ] No")
			}
		case fieldChoice:
			valStr = sm.styles.TabActive.Render("◀ " + f.value() + " ▶")
		default:
			valStr = f.input.View()
		}

		line := fmt.Sprintf("%s%s %s", cursor, lbl, valStr)
		if focused && f.hint != "" && maxW > 70 {
			line += "  " + sm.styles.Muted.Render("("+f.hint+")")
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

func sessionPasswordEnvKey(name string) string {
	clean := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return '_'
	}, strings.ToUpper(name))
	return "ABACURA_" + clean + "_PASSWORD"
}
