package tui

import (
	"strings"
	"testing"
)

func TestSideFocusFooter(t *testing.T) {
	var m Model
	m.sideFocus = true
	m.width, m.height = 120, 40
	got := m.renderStatusBar()
	if !strings.Contains(got, "back to tasks") || strings.Contains(got, "delete") {
		t.Fatalf("sidebar footer: %q", got)
	}
}
