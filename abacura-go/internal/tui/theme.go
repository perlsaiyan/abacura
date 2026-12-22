package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// Theme defines a complete color palette for the Abacura TUI.
// Empty Base/Text strings (as in "terminal") inherit the host terminal's default colors.
type Theme struct {
	Name        string
	Label       string
	Description string

	Base        string // main output canvas background
	Mantle      string // sidebars, tab bar, status bar background
	Surface0    string // active tab & elevated controls background
	Surface1    string // inactive pane borders & dividers
	Overlay0    string // muted hints / secondary labels
	Text        string // default primary foreground
	Subtext     string // secondary text (status bar, inactive tabs)
	Accent      string // active pane border & primary highlight
	Title       string // sidebar section headings & modal borders
	CommsAccent string // communications panel border
	Warn        string // badges, drag highlight, AI confirm bar
	Success     string // connected indicator & positive feedback
	Danger      string // disconnected indicator & combat badge
}

var builtinThemes = []Theme{
	{
		Name:        "mocha",
		Label:       "Catppuccin Mocha",
		Description: "Warm low-glare espresso dark theme (recommended)",
		Base:        "#1e1e2e",
		Mantle:      "#181825",
		Surface0:    "#313244",
		Surface1:    "#45475a",
		Overlay0:    "#6c7086",
		Text:        "#cdd6f4",
		Subtext:     "#a6adc8",
		Accent:      "#b4befe",
		Title:       "#89dceb",
		CommsAccent: "#cba6f7",
		Warn:        "#f9e2af",
		Success:     "#a6e3a1",
		Danger:      "#f38ba8",
	},
	{
		Name:        "macchiato",
		Label:       "Catppuccin Macchiato",
		Description: "Deep twilight blue-grey with soft pastel accents",
		Base:        "#24273a",
		Mantle:      "#1e2030",
		Surface0:    "#363a4f",
		Surface1:    "#494d64",
		Overlay0:    "#6e738d",
		Text:        "#cad3f5",
		Subtext:     "#a5adcb",
		Accent:      "#b7bdf8",
		Title:       "#91d7e3",
		CommsAccent: "#c6a0f6",
		Warn:        "#eed49f",
		Success:     "#a6da95",
		Danger:      "#ed8796",
	},
	{
		Name:        "frappe",
		Label:       "Catppuccin Frappe",
		Description: "Softer muted slate dark theme for bright rooms",
		Base:        "#303446",
		Mantle:      "#292c3c",
		Surface0:    "#414559",
		Surface1:    "#51576d",
		Overlay0:    "#737994",
		Text:        "#c6d0f5",
		Subtext:     "#a5adce",
		Accent:      "#babbf1",
		Title:       "#99d1db",
		CommsAccent: "#ca9ee6",
		Warn:        "#e5c890",
		Success:     "#a6d189",
		Danger:      "#e78284",
	},
	{
		Name:        "tokyo",
		Label:       "Tokyo Night",
		Description: "Crisp indigo night palette with neon cyan & blue accents",
		Base:        "#1a1b26",
		Mantle:      "#16161e",
		Surface0:    "#292e42",
		Surface1:    "#3b4261",
		Overlay0:    "#565f89",
		Text:        "#c0caf5",
		Subtext:     "#a9b1d6",
		Accent:      "#7aa2f7",
		Title:       "#7dcfff",
		CommsAccent: "#bb9af7",
		Warn:        "#e0af68",
		Success:     "#9ece6a",
		Danger:      "#f7768e",
	},
	{
		Name:        "gruvbox",
		Label:       "Gruvbox Dark",
		Description: "Warm earthy retro palette with amber & olive tones",
		Base:        "#282828",
		Mantle:      "#1d2021",
		Surface0:    "#3c3836",
		Surface1:    "#504945",
		Overlay0:    "#928374",
		Text:        "#ebdbb2",
		Subtext:     "#d5c4a1",
		Accent:      "#fabd2f",
		Title:       "#83a598",
		CommsAccent: "#d3869b",
		Warn:        "#fe8019",
		Success:     "#b8bb26",
		Danger:      "#fb4934",
	},
	{
		Name:        "nord",
		Label:       "Nord",
		Description: "Cool arctic blue-grey palette with frost accents",
		Base:        "#2e3440",
		Mantle:      "#242933",
		Surface0:    "#3b4252",
		Surface1:    "#4c566a",
		Overlay0:    "#7b88a1",
		Text:        "#eceff4",
		Subtext:     "#d8dee9",
		Accent:      "#88c0d0",
		Title:       "#8fbcbb",
		CommsAccent: "#b48ead",
		Warn:        "#ebcb8b",
		Success:     "#a3be8c",
		Danger:      "#bf616a",
	},
	{
		Name:        "rose-pine",
		Label:       "Rose Pine",
		Description: "Cozy low-contrast plum with muted rose & iris accents",
		Base:        "#191724",
		Mantle:      "#1f1d2e",
		Surface0:    "#26233a",
		Surface1:    "#403d52",
		Overlay0:    "#6e6a86",
		Text:        "#e0def4",
		Subtext:     "#908caa",
		Accent:      "#ebbcba",
		Title:       "#9ccfd8",
		CommsAccent: "#c4a7e7",
		Warn:        "#f6c177",
		Success:     "#31748f",
		Danger:      "#eb6f92",
	},
	{
		Name:        "terminal",
		Label:       "Terminal Default",
		Description: "Inherits your terminal background & transparency",
		Base:        "",
		Mantle:      "",
		Surface0:    "#3b4261",
		Surface1:    "#3b4261",
		Overlay0:    "#6c7086",
		Text:        "",
		Subtext:     "#a9b1d6",
		Accent:      "#7aa2f7",
		Title:       "#7dcfff",
		CommsAccent: "#bb9af7",
		Warn:        "#e0af68",
		Success:     "#9ece6a",
		Danger:      "#f7768e",
	},
}

// BuiltinThemes returns a copy of all registered TUI themes.
func BuiltinThemes() []Theme {
	out := make([]Theme, len(builtinThemes))
	copy(out, builtinThemes)
	return out
}

// ThemeNames returns the canonical names of all built-in themes in display order.
func ThemeNames() []string {
	names := make([]string, len(builtinThemes))
	for i, t := range builtinThemes {
		names[i] = t.Name
	}
	return names
}

// ResolveTheme looks up a theme by canonical name or common alias (e.g. "catppuccin-mocha", "dark").
// Returns (theme, true) on exact/alias match, or (mocha, false) if unknown.
func ResolveTheme(name string) (Theme, bool) {
	norm := strings.ToLower(strings.TrimSpace(name))
	switch norm {
	case "", "dark", "default", "catppuccin", "catppuccin-mocha", "cappuccino", "cappuchino":
		norm = "mocha"
	case "catppuccin-frappe":
		norm = "frappe"
	case "catppuccin-macchiato":
		norm = "macchiato"
	case "tokyo-night", "tokyonight":
		norm = "tokyo"
	case "rosepine", "rose_pine":
		norm = "rose-pine"
	case "none", "transparent", "native":
		norm = "terminal"
	}
	for _, t := range builtinThemes {
		if t.Name == norm {
			return t, true
		}
	}
	return builtinThemes[0], false
}

// FormatThemeList produces a human-readable list of themes for `#theme`.
func FormatThemeList(activeName string) string {
	active, _ := ResolveTheme(activeName)
	var b strings.Builder
	fmt.Fprintf(&b, "# Themes (active: %s — %s):\n", active.Name, active.Label)
	for _, t := range builtinThemes {
		mark := " "
		if t.Name == active.Name {
			mark = "*"
		}
		bg := t.Base
		if bg == "" {
			bg = "inherit"
		}
		fmt.Fprintf(&b, " %s %-10s  %-22s  [bg:%-7s]  %s\n", mark, t.Name, t.Label, bg, t.Description)
	}
	b.WriteString("  Use `#theme <name>` to switch live (persisted to config.toml).")
	return b.String()
}

// StylesForTheme constructs the full Lip Gloss v2 Styles set for a Theme.
func StylesForTheme(t Theme) Styles {
	withBase := func(s lipgloss.Style) lipgloss.Style {
		if t.Base != "" {
			s = s.Background(lipgloss.Color(t.Base))
		}
		if t.Text != "" {
			s = s.Foreground(lipgloss.Color(t.Text))
		}
		return s
	}
	withMantle := func(s lipgloss.Style) lipgloss.Style {
		if t.Mantle != "" {
			s = s.Background(lipgloss.Color(t.Mantle))
		}
		if t.Text != "" {
			s = s.Foreground(lipgloss.Color(t.Text))
		}
		return s
	}
	withBorderBG := func(s lipgloss.Style, bg string) lipgloss.Style {
		if bg != "" {
			s = s.BorderBackground(lipgloss.Color(bg))
		}
		return s
	}

	tabBar := lipgloss.NewStyle().Foreground(lipgloss.Color(t.Subtext))
	if t.Mantle != "" {
		tabBar = tabBar.Background(lipgloss.Color(t.Mantle))
	}
	tabActive := lipgloss.NewStyle().Bold(true).Background(lipgloss.Color(t.Surface0)).Foreground(lipgloss.Color(t.Accent)).Padding(0, 1)
	if t.Text != "" {
		tabActive = tabActive.Foreground(lipgloss.Color(t.Text))
	}
	tabInactive := lipgloss.NewStyle().Foreground(lipgloss.Color(t.Subtext)).Padding(0, 1)
	if t.Mantle != "" {
		tabInactive = tabInactive.Background(lipgloss.Color(t.Mantle))
	}

	statusBar := lipgloss.NewStyle().Foreground(lipgloss.Color(t.Subtext)).Padding(0, 1)
	if t.Mantle != "" {
		statusBar = statusBar.Background(lipgloss.Color(t.Mantle))
	}

	confirmFG := t.Mantle
	if confirmFG == "" {
		confirmFG = "#181825"
	}

	return Styles{
		TabBar:       tabBar,
		TabActive:    tabActive,
		TabInactive:  tabInactive,
		TabBadge:     lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(t.Warn)),
		PaneBorder:   withBorderBG(withBase(lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color(t.Surface1))), t.Base),
		PaneActive:   withBorderBG(withBase(lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color(t.Accent))), t.Base),
		Sidebar:      withBorderBG(withMantle(lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color(t.Surface1)).Padding(0, 1)), t.Mantle),
		SidebarDrag:  withBorderBG(withMantle(lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color(t.Warn)).Padding(0, 1)), t.Mantle),
		SidebarTitle: lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(t.Title)),
		CommsBox:     withBorderBG(withMantle(lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color(t.CommsAccent)).Padding(0, 1)), t.Mantle),
		StatusBar:    statusBar,
		InputBox:     withBorderBG(withBase(lipgloss.NewStyle().Border(lipgloss.NormalBorder(), true, false, false, false).BorderForeground(lipgloss.Color(t.Surface1))), t.Base),
		ModalBox:     withBorderBG(withMantle(lipgloss.NewStyle().Border(lipgloss.DoubleBorder()).BorderForeground(lipgloss.Color(t.Title)).Padding(0, 1)), t.Mantle),
		ConfirmBar:   lipgloss.NewStyle().Bold(true).Background(lipgloss.Color(t.Warn)).Foreground(lipgloss.Color(confirmFG)).Padding(0, 1),
		Muted:        lipgloss.NewStyle().Foreground(lipgloss.Color(t.Overlay0)),
		Connected:    lipgloss.NewStyle().Foreground(lipgloss.Color(t.Success)),
		Disconnected: lipgloss.NewStyle().Foreground(lipgloss.Color(t.Danger)),
		CombatBadge:  lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(t.Danger)),
	}
}

// ApplyViewTheme sets native Bubble Tea v2 terminal background/foreground colors (OSC 10/11)
// so even MUD ANSI resets (\x1b[0m) render against the warm theme base instead of stark black.
func ApplyViewTheme(v *tea.View, t Theme) {
	if v == nil {
		return
	}
	if t.Base != "" {
		v.BackgroundColor = lipgloss.Color(t.Base)
	} else {
		v.BackgroundColor = nil
	}
	if t.Text != "" {
		v.ForegroundColor = lipgloss.Color(t.Text)
	} else {
		v.ForegroundColor = nil
	}
}
