package kallisti

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// CommsMessage represents a parsed Legends of Kallisti communication line.
type CommsMessage struct {
	Channel string
	Speaker string
}

// CommsRouter classifies Legends of Kallisti chat/tell/channel lines and applies
// per-channel toggles and per-speaker gags before forwarding them to Session.AppendComms.
type CommsRouter struct {
	mu       sync.RWMutex
	disabled map[string]bool
	gagged   map[string]bool
}

var (
	reCommsMarketInfo   = regexp.MustCompile(`^<Market: the MGSE supervisor>\s+(.+)$`)
	reCommsCommon       = regexp.MustCompile(`^<([A-Za-z0-9_-]+):\s+([^>(]+?)(?:\s+\([^)]*\))?>\s+'(.*)'$`)
	reCommsGroupOther   = regexp.MustCompile(`^\*\*([^:]+):\s+'(.*)'\s*$`)
	reCommsGroupSelf    = regexp.MustCompile(`^You grouptell:\s+(.+)$`)
	reCommsClanSelf     = regexp.MustCompile(`^You cchat,\s+'(.*)'$`)
	reCommsRoleplay     = regexp.MustCompile(`^\{RolePlay:\s+([^}]+)\}\s+'(.*)'$`)
	reCommsGemote       = regexp.MustCompile(`^<Gemote>\s+'(.*)'$`)
	reCommsShout        = regexp.MustCompile(`^([A-Za-z][A-Za-z' -]{0,30}?)\s+(?:shout|shouts),\s+'(.*)'$`)
	reCommsYell         = regexp.MustCompile(`^([A-Za-z][A-Za-z' -]{0,30}?)\s+(?:yell|yells,)\s+'(.*)'$`)
	reCommsImmChat      = regexp.MustCompile(`^\[([A-Za-z0-9_]+):(?:\([^)]*\))?\]\s+'(.*)'$`)
	reCommsRequestOther = regexp.MustCompile(`^\[([A-Za-z0-9_]+)\s+\([^)]*\)\s+Requests:\]\s+'(.*)'$`)
	reCommsRequestSelf  = regexp.MustCompile(`^You request,\s+'(.*)'$`)
	reCommsRespond      = regexp.MustCompile(`^\[([A-Za-z0-9_]+)\s+responds to\s+([^\]]+):\]\s+'(.*)'$`)
	reCommsWorld        = regexp.MustCompile(`^The winds whisper,\s+(.+)$`)
	reCommsSay          = regexp.MustCompile(`^([A-Za-z][A-Za-z' -]{0,30}?)\s+says?,\s+'(.*)'$`)
	reCommsWhisper      = regexp.MustCompile(`^([A-Za-z][A-Za-z' -]{0,30}?)\s+whispers to you,\s+'(.*)'$`)
	reCommsTellSelf     = regexp.MustCompile(`^You tell\s+([^,]+),\s+'(.*)'$`)
	reCommsTellOther    = regexp.MustCompile(`^([A-Za-z][A-Za-z' -]{0,30}?)(?:\s+\([^)]*\))?(?:\{[^}]*\})?\s+tells you,\s+'(.*)'$`)
)

// NewCommsRouter constructs a Kallisti channel router with all channels enabled by default.
func NewCommsRouter() *CommsRouter {
	return &CommsRouter{
		disabled: make(map[string]bool),
		gagged:   make(map[string]bool),
	}
}

// Match classifies a stripped MUD line into a Kallisti comms channel and speaker.
func MatchCommsLine(stripped string) (CommsMessage, bool) {
	line := strings.TrimSpace(stripped)
	if line == "" {
		return CommsMessage{}, false
	}

	if reCommsMarketInfo.MatchString(line) {
		return CommsMessage{Channel: "market_info", Speaker: "mgse"}, true
	}
	if m := reCommsCommon.FindStringSubmatch(line); m != nil {
		return CommsMessage{
			Channel: strings.ToLower(strings.TrimSpace(m[1])),
			Speaker: strings.ToLower(strings.TrimSpace(m[2])),
		}, true
	}
	if m := reCommsGroupOther.FindStringSubmatch(line); m != nil {
		return CommsMessage{Channel: "group", Speaker: strings.ToLower(strings.TrimSpace(m[1]))}, true
	}
	if reCommsGroupSelf.MatchString(line) {
		return CommsMessage{Channel: "group", Speaker: "you"}, true
	}
	if reCommsClanSelf.MatchString(line) {
		return CommsMessage{Channel: "clan", Speaker: "you"}, true
	}
	if m := reCommsRoleplay.FindStringSubmatch(line); m != nil {
		return CommsMessage{Channel: "roleplay", Speaker: strings.ToLower(strings.TrimSpace(m[1]))}, true
	}
	if reCommsGemote.MatchString(line) {
		return CommsMessage{Channel: "gemote", Speaker: ""}, true
	}
	if m := reCommsImmChat.FindStringSubmatch(line); m != nil {
		return CommsMessage{Channel: "imm", Speaker: strings.ToLower(strings.TrimSpace(m[1]))}, true
	}
	if m := reCommsRequestOther.FindStringSubmatch(line); m != nil {
		return CommsMessage{Channel: "request", Speaker: strings.ToLower(strings.TrimSpace(m[1]))}, true
	}
	if reCommsRequestSelf.MatchString(line) {
		return CommsMessage{Channel: "request", Speaker: "you"}, true
	}
	if m := reCommsRespond.FindStringSubmatch(line); m != nil {
		return CommsMessage{Channel: "respond", Speaker: strings.ToLower(strings.TrimSpace(m[1]))}, true
	}
	if reCommsWorld.MatchString(line) {
		return CommsMessage{Channel: "world", Speaker: "world"}, true
	}
	if reCommsTellSelf.MatchString(line) {
		return CommsMessage{Channel: "tell", Speaker: "you"}, true
	}
	if m := reCommsTellOther.FindStringSubmatch(line); m != nil {
		return CommsMessage{Channel: "tell", Speaker: strings.ToLower(strings.TrimSpace(m[1]))}, true
	}
	if m := reCommsWhisper.FindStringSubmatch(line); m != nil {
		return CommsMessage{Channel: "whisper", Speaker: strings.ToLower(strings.TrimSpace(m[1]))}, true
	}
	if m := reCommsShout.FindStringSubmatch(line); m != nil {
		return CommsMessage{Channel: "shout", Speaker: strings.ToLower(strings.TrimSpace(m[1]))}, true
	}
	if m := reCommsYell.FindStringSubmatch(line); m != nil {
		return CommsMessage{Channel: "yell", Speaker: strings.ToLower(strings.TrimSpace(m[1]))}, true
	}
	if m := reCommsSay.FindStringSubmatch(line); m != nil {
		return CommsMessage{Channel: "say", Speaker: strings.ToLower(strings.TrimSpace(m[1]))}, true
	}
	return CommsMessage{}, false
}

// Route checks whether a line is a Kallisti comm and allowed by current channel/speaker filters.
// When matched and enabled, it returns timestamped raw and stripped strings for AppendComms.
func (r *CommsRouter) Route(raw, stripped string, now time.Time) (string, string, CommsMessage, bool) {
	msg, ok := MatchCommsLine(stripped)
	if !ok {
		return "", "", CommsMessage{}, false
	}
	r.mu.RLock()
	muted := r.disabled[msg.Channel] || (msg.Speaker != "" && r.gagged[msg.Speaker])
	r.mu.RUnlock()
	if muted {
		return "", "", msg, false
	}

	ts := now.Format("15:04")
	fmtRaw := fmt.Sprintf("\x1b[90m[%s]\x1b[0m %s", ts, strings.TrimRight(raw, "\r\n"))
	fmtStripped := fmt.Sprintf("[%s] %s", ts, strings.TrimSpace(stripped))
	return fmtRaw, fmtStripped, msg, true
}

// SetChannel enables or disables a channel in the Comms panel.
func (r *CommsRouter) SetChannel(channel string, enabled bool) {
	ch := strings.ToLower(strings.TrimSpace(channel))
	if ch == "" {
		return
	}
	r.mu.Lock()
	if enabled {
		delete(r.disabled, ch)
	} else {
		r.disabled[ch] = true
	}
	r.mu.Unlock()
}

// SetSpeaker enables (ungags) or disables (gags) a speaker in the Comms panel.
func (r *CommsRouter) SetSpeaker(speaker string, enabled bool) {
	sp := strings.ToLower(strings.TrimSpace(speaker))
	if sp == "" {
		return
	}
	r.mu.Lock()
	if enabled {
		delete(r.gagged, sp)
	} else {
		r.gagged[sp] = true
	}
	r.mu.Unlock()
}

// Status returns a human-readable summary of muted channels and gagged speakers.
func (r *CommsRouter) Status() string {
	r.mu.RLock()
	var muted, gagged []string
	for k := range r.disabled {
		muted = append(muted, k)
	}
	for k := range r.gagged {
		gagged = append(gagged, k)
	}
	r.mu.RUnlock()
	sort.Strings(muted)
	sort.Strings(gagged)

	mStr := "none"
	if len(muted) > 0 {
		mStr = strings.Join(muted, ", ")
	}
	gStr := "none"
	if len(gagged) > 0 {
		gStr = strings.Join(gagged, ", ")
	}
	return fmt.Sprintf("Comms Panel (press F4 to show/hide, drag bottom border to resize, scroll with mouse wheel)\n  Muted channels: %s\n  Gagged speakers: %s\n  Usage: #comms <channel> on|off | #comms gag|ungag <speaker> | #commstog channel|speaker <name> on|off",
		mStr, gStr)
}
