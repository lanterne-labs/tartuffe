package news

import (
	"testing"

	"digital-mirror/backend/search"
)

func TestWithoutSatire(t *testing.T) {
	in := []search.NewsResult{
		{Link: "https://www.legorafi.fr/2026/08/24/nice-les-fournitures-scolaires/"},
		{Link: "https://lamentable.fr/2026/08/26/sondages-presidentielles-2027/"},
		{Link: "https://www.lefigaro.fr/politique/un-article"},
		{Link: "https://m.legorafi.fr/une-page"},
		// A press site whose name ends like a satire site is not one.
		{Link: "https://www.pasdelamentable.fr/un-article"},
		{Link: "://not a url"},
	}
	kept := withoutSatire(in)
	if len(kept) != 3 {
		t.Fatalf("kept %d results, want 3: %+v", len(kept), kept)
	}
	for _, r := range kept {
		if isSatire(r.Link) {
			t.Errorf("a satire page was kept: %s", r.Link)
		}
	}
}
