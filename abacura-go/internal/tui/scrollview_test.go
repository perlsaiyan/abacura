package tui

import (
	"fmt"
	"testing"
)

func BenchmarkScrollView10kLines(b *testing.B) {
	sv := NewScrollView(10000)
	sv.SetSize(100, 35)
	for i := 0; i < 10000; i++ {
		sv.Append(fmt.Sprintf("\x1b[32mLine %05d: A fierce goblin strikes you for %d damage!\x1b[0m", i, i%40))
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sv.Append("\x1b[31mNew incoming combat line during 10k-line scrollback!\x1b[0m")
		_ = sv.View()
	}
}
