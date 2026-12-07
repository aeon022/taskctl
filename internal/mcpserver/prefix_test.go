package mcpserver

import (
	"testing"

	"github.com/aeon022/taskctl/internal/models"
)

func TestDifferentPrefixesAreNotDuplicates(t *testing.T) {
	if got := duplicates([]models.Task{{Title: "Arbeit: Bericht"}, {Title: "Privat: Bericht"}}); len(got) != 0 {
		t.Fatal(got)
	}
	if got := duplicates([]models.Task{{Title: "Privat: Bericht"}, {Title: "Bericht"}}); len(got) != 1 {
		t.Fatal(got)
	}
}
