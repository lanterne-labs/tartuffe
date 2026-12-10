package extractor

import (
	"os"
	"testing"
	"time"
)

func TestPageDate(t *testing.T) {
	article := `<p>` + "Le texte de l'article, assez long pour être un article. " + `</p>`
	cases := []struct {
		name string
		html string
		want string // "" = no date
	}{
		{
			// revolutionpermanente.fr: no date of its own, a dated archive link in the sidebar (audit 2026-12-02).
			name: "a day-first date of the page, a sidebar link to an old issue",
			html: `<html><body><article><h1>La Gen Z peut-elle dépasser l'hyperpolitique ?</h1><time datetime="28-11-2026">28 . 11 . 26</time>` + article +
				`</article><aside><ul><li><a href="RPdimanche-11-novembre-2018"><time datetime="2018-11-11"><h4>RP dimanche</h4></time></a></li></ul></aside></body></html>`,
			want: "2026-11-28",
		},
		{
			name: "no date but a sidebar link",
			html: `<html><body><article><h1>Titre</h1>` + article +
				`</article><aside><a href="RPdimanche-11-novembre-2018"><time datetime="2018-11-11">RP dimanche</time></a></aside></body></html>`,
			want: "",
		},
		{
			name: "the page's own time element is read",
			html: `<html><body><article><h1>Titre</h1><time datetime="2026-11-24">24 novembre 2026</time>` + article +
				`</article><aside><a href="/old"><time datetime="2018-11-11">11 nov 2018</time></a></aside></body></html>`,
			want: "2026-11-24",
		},
		{
			// francetvpro.fr: no date of its own, a year in the guest's biography (audit 2026-12-10).
			name: "a year in the text is not the page's date",
			html: `<html><body><article><h1>Face aux Outre-mer</h1><p>Ancien ministre, il a dirigé le gouvernement de mai 2005 à mai 2007. Il a officialisé sa candidature le 20&nbsp;novembre 2026.</p>` + article +
				`</article><footer>© 2005 Une chaîne</footer></body></html>`,
			want: "",
		},
		{
			name: "a page of a first of January that says so in its metadata",
			html: `<html><head><meta property="article:published_time" content="2021-01-01T00:00:00+01:00"></head><body><article><h1>Les vœux</h1>` + article + `</article></body></html>`,
			want: "2021-01-01",
		},
		{
			name: "metadata wins",
			html: `<html><head><meta property="article:published_time" content="2025-03-04T10:00:00+01:00"></head><body><article>` + article +
				`<a href="/x"><time datetime="2019-01-01">x</time></a></article></body></html>`,
			want: "2025-03-04",
		},
		{
			name: "a placeholder before the web is no date",
			html: `<html><head><meta property="article:published_time" content="1970-01-01T00:00:00Z"></head><body>` + article + `</body></html>`,
			want: "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := pageDate([]byte(c.html))
			switch {
			case c.want == "" && got != nil:
				t.Fatalf("pageDate = %s, want none", got.Format(time.DateOnly))
			case c.want != "" && (got == nil || got.Format(time.DateOnly) != c.want):
				t.Fatalf("pageDate = %v, want %s", got, c.want)
			}
		})
	}
}

// The real page of the audit of 2026-12-02, when it is at hand: its own date
// is written « 28-11-2026 » in the header, the sidebar links to an issue of
// 2018-11-11.
func TestPageDateRevolutionPermanente(t *testing.T) {
	b, err := os.ReadFile(os.Getenv("RP_HTML"))
	if err != nil {
		t.Skip("RP_HTML not set")
	}
	if got := pageDate(b); got == nil || got.Format(time.DateOnly) != "2026-11-28" {
		t.Fatalf("pageDate = %v, want 2026-11-28", got)
	}
}
