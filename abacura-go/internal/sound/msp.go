package sound

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

var mspSoundRe = regexp.MustCompile(`^!!SOUND\(([^)\s]+)`)

// Player handles non-blocking MSP !!SOUND(...) playback using a local audio CLI.
type Player struct {
	SoundDir string
	Command  string // optional explicit player binary (e.g., paplay, aplay, afplay, ffplay)
}

func NewPlayer(soundDir, command string) *Player {
	return &Player{
		SoundDir: soundDir,
		Command:  command,
	}
}

// ParseMSP extracts the sound filename from an MSP `!!SOUND(file.wav ...)` line.
func ParseMSP(line string) (filename string, ok bool) {
	m := mspSoundRe.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return "", false
	}
	name := filepath.Base(strings.TrimSpace(m[1]))
	if name == "" || name == "." || name == "Off" || name == "off" {
		return "", false
	}
	return name, true
}

// PlayAsync plays filename from SoundDir in a detached goroutine without blocking the session.
func (p *Player) PlayAsync(filename string) {
	if p == nil || p.SoundDir == "" || filename == "" {
		return
	}
	fullPath := filepath.Join(p.SoundDir, filepath.Base(filename))
	if _, err := os.Stat(fullPath); err != nil {
		return
	}
	bin := p.resolvePlayer()
	if bin == "" {
		return
	}
	go func() {
		var cmd *exec.Cmd
		if strings.HasSuffix(bin, "ffplay") {
			cmd = exec.Command(bin, "-nodisp", "-autoexit", "-loglevel", "quiet", fullPath)
		} else {
			cmd = exec.Command(bin, fullPath)
		}
		_ = cmd.Run()
	}()
}

func (p *Player) resolvePlayer() string {
	if p.Command != "" {
		if path, err := exec.LookPath(p.Command); err == nil {
			return path
		}
	}
	for _, cand := range []string{"paplay", "pw-play", "aplay", "afplay", "ffplay"} {
		if path, err := exec.LookPath(cand); err == nil {
			return path
		}
	}
	return ""
}
