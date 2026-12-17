package extractor

import (
	"strings"
	"testing"
)

func TestStripDisplacedLead(t *testing.T) {
	const (
		chapo = "Les 20 et 27 juin prochains ont lieu les élections régionales, et vous allez élire vos conseillers régionaux."
		body1 = "Comme tous les acteurs publics, les régions ont certaines compétences qui leur sont propres."
		body2 = "Dans l'éducation par exemple, les compétences sont clairement réparties entre les collectivités."
		body3 = "C'est donc la région qui finance la construction et l'entretien des lycées de son territoire."
		body4 = "Les régions organisent aussi les transports ferroviaires régionaux et les transports scolaires."
		card  = "En continuant d'affirmer qu'Eric Zemmour a sa place dans une primaire de la droite, David Lisnard met à mal le camp de Gabriel Attal."
		card2 = "Mais il prévient : si la primaire ne se fait pas, il ira jusqu'au bout de sa candidature."
	)
	body := body1 + " " + body2 + " " + body3 + " " + body4
	// The page: the article, then a card of another article under it.
	page := []byte(`<html><head><meta name="description" content="` + card + `"></head><body>
<h1>A quoi sert un conseil régional ?</h1><div class="chapo">` + chapo + `</div>
<div class="article__legacy__content"><p><span>` + body1 + `</span> ` + body2 + `</p><p>` + body3 + ` ` + body4 + `</p></div>
<script>var x = "` + body1 + `";</script>
<section><article><p><a href="/autre">Primaire de la droite</a></p><p>` + card + ` ` + card2 + `</p></article></section>
</body></html>`)

	cases := []struct {
		name, content, want string
	}{
		{"a card of another article first", card + " " + card2 + " " + body, body},
		{"the article's own lead first: unchanged", chapo + " " + body, chapo + " " + body},
		{"the body alone: unchanged", body, body},
		{"a lead the page does not hold: unchanged", "Un texte que la page ne contient pas du tout, ajouté par ailleurs. " + body, "Un texte que la page ne contient pas du tout, ajouté par ailleurs. " + body},
		{"too little text after the lead: unchanged", card + " " + body1, card + " " + body1},
	}
	for _, c := range cases {
		if got := stripDisplacedLead(c.content, page); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}

	if got := stripDisplacedLead(card+" "+body, nil); got != card+" "+body {
		t.Errorf("no page: the content must stay")
	}

	// A lead longer than the bound stays: it is more likely the article.
	long := strings.Repeat(card+" ", leadTrimMaxPrefix/len(card)+2)
	longPage := []byte(`<body><p>` + body + `</p><article><p>` + long + `</p></article></body>`)
	if got := stripDisplacedLead(long+body, longPage); got != long+body {
		t.Errorf("a lead longer than %d bytes must stay", leadTrimMaxPrefix)
	}
}

func TestLeadBefore(t *testing.T) {
	const lead = "Avec Eric Zemmour, « vous flinguez la primaire », pointe Bruno Retailleau. "
	const body = "Comme tous les acteurs publics, les régions ont certaines compétences qui leur sont propres, et elles ne font pas face aux mêmes problèmes."
	cases := []struct {
		name, stored, clean string
		want                int
	}{
		{"a lead before the body", lead + body, body, len(lead)},
		{"the body first", body, body, 0},
		{"another text", lead + "Un autre article, sans rapport avec le texte relu.", body, 0},
		{"a clean text too short to trust", lead + body, body[:40], 0},
		{"a lead longer than the bound", strings.Repeat(lead, leadTrimMaxPrefix/len(lead)+2) + body, body, 0},
	}
	for _, c := range cases {
		if got := LeadBefore(c.stored, c.clean); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}
