package kallisti

import (
	"strings"
	"testing"
	"time"
)

func TestMatchCommsLine(t *testing.T) {
	cases := []struct {
		line    string
		wantOK  bool
		channel string
		speaker string
	}{
		{"<Gossip: Puff> 'Two wifi engineers got married.'", true, "gossip", "puff"},
		{"<Gossip: Taszlehoff (Shade)> 'morning'", true, "gossip", "taszlehoff"},
		{"<Clan: Atropa> 'huehue'", true, "clan", "atropa"},
		{"<Hero: Puff> 'Watch out for Outlaw Supreme Pif!'", true, "hero", "puff"},
		{"<Market: the MGSE supervisor> 'Lapis Lazuli stocks are falling.'", true, "market_info", "mgse"},
		{"**Whitechain: 'huehuehue' ", true, "group", "whitechain"},
		{"You grouptell: heading east", true, "group", "you"},
		{"You cchat, 'omw'", true, "clan", "you"},
		{"Vajra tells you, 'where are you?'", true, "tell", "vajra"},
		{"Vajra (Anicca) tells you, 'need a heal?'", true, "tell", "vajra"},
		{"You tell Vajra (Anicca){Rp}, 'at 15E 131N'", true, "tell", "you"},
		{"Lezalas whispers to you, 'I'm on it.'", true, "whisper", "lezalas"},
		{"You say, 'hello there'", true, "say", "you"},
		{"Bob says, 'welcome'", true, "say", "bob"},
		{"You yell 'Come out and fight!'", true, "yell", "you"},
		{"Krug yells, 'charge!'", true, "yell", "krug"},
		{"You shout, 'anyone on?'", true, "shout", "you"},
		{"{RolePlay: Elara} 'Hail travelers'", true, "roleplay", "elara"},
		{"<Gemote> 'Puff waves happily.'", true, "gemote", ""},
		{"[Whitechain:(Vajra)] 'blurp'", true, "imm", "whitechain"},
		{"The winds whisper, a storm approaches.", true, "world", "world"},
		// Non-comms lines must not match:
		{"You hit 8 of 9 attacks for 891 damage.", false, "", ""},
		{"A massive harvester spider is dead!  R.I.P.", false, "", ""},
		{"< Pif | 9633h 10226m 5953s | fIHVS >", false, "", ""},
		{"The cathedral bell of Midgaard chimes 4 times.", false, "", ""},
	}

	for _, tc := range cases {
		got, ok := MatchCommsLine(tc.line)
		if ok != tc.wantOK {
			t.Errorf("MatchCommsLine(%q) ok=%v, want %v (got %+v)", tc.line, ok, tc.wantOK, got)
			continue
		}
		if ok && (got.Channel != tc.channel || got.Speaker != tc.speaker) {
			t.Errorf("MatchCommsLine(%q) = %+v, want channel=%q speaker=%q", tc.line, got, tc.channel, tc.speaker)
		}
	}
}

func TestCommsRouterFilteringAndTimestamp(t *testing.T) {
	r := NewCommsRouter()
	now := time.Date(2026, 12, 22, 21, 35, 0, 0, time.UTC)

	raw, stripped, msg, ok := r.Route("\x1b[33m<Gossip: Puff> 'hi'\x1b[0m", "<Gossip: Puff> 'hi'", now)
	if !ok || msg.Channel != "gossip" || msg.Speaker != "puff" {
		t.Fatalf("expected match, got ok=%v msg=%+v", ok, msg)
	}
	if !strings.HasPrefix(stripped, "[21:35] <Gossip: Puff>") {
		t.Fatalf("unexpected stripped timestamp format: %q", stripped)
	}
	if !strings.Contains(raw, "\x1b[33m<Gossip: Puff>") {
		t.Fatalf("expected original ANSI color preserved in raw: %q", raw)
	}

	// Mute market_info channel
	r.SetChannel("market_info", false)
	if _, _, _, ok := r.Route("<Market: the MGSE supervisor> 'stocks'", "<Market: the MGSE supervisor> 'stocks'", now); ok {
		t.Fatalf("expected market_info to be muted")
	}

	// Gag speaker
	r.SetSpeaker("puff", false)
	if _, _, _, ok := r.Route("<Gossip: Puff> 'hi'", "<Gossip: Puff> 'hi'", now); ok {
		t.Fatalf("expected speaker puff to be gagged")
	}
	r.SetSpeaker("puff", true)
	if _, _, _, ok := r.Route("<Gossip: Puff> 'hi'", "<Gossip: Puff> 'hi'", now); !ok {
		t.Fatalf("expected speaker puff to be ungagged")
	}
}
