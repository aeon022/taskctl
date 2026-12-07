package mcpserver

import (
	"testing"
	"time"

	"github.com/aeon022/taskctl/internal/models"
)

func TestDuplicatesAndDueBefore(t *testing.T) {
	d1 := time.Date(2026, 12, 2, 9, 0, 0, 0, time.Local)
	d2 := d1.AddDate(0, 1, 0)
	in := []models.Task{
		{Title: "George-Umsätze", List: "Bank", DueDate: &d1},
		{Title: "Brücke: George-Umsätze", List: "Projekte", DueDate: &d1},
		{Title: "George-Umsätze", List: "Bank", DueDate: &d2},
		{Title: "Brevo-Liste", List: "A"},
		{Title: "brevo-liste ", List: "A"},
		{Title: "allein", List: "A"},
	}
	if g := duplicates(in); len(g) != 2 || len(g[0]) != 2 || len(g[1]) != 2 {
		t.Fatalf("groups: %v", g)
	}
	if got := dueBefore(in, d2); len(got) != 2 {
		t.Fatalf("dueBefore: %v", got)
	}
}
