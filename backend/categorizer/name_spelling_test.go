package categorizer

import "testing"

func TestRepairSubjectSpelling(t *testing.T) {
	cases := []struct{ name, fact, subject, want string }{
		{"one letter missing", "Xavier Bertand a affirmé avoir obtenu l'interdiction de deux conférences.", "Xavier Bertrand",
			"Xavier Bertrand a affirmé avoir obtenu l'interdiction de deux conférences."},
		{"two letters", "Raphaël Gluksmann a déclaré que Jean-Luc Mélenchon fait trop peur.", "Raphaël Glucksmann",
			"Raphaël Glucksmann a déclaré que Jean-Luc Mélenchon fait trop peur."},
		{"three letters in a row", "Bruno Retailllau participera à la réunion.", "Bruno Retailleau",
			"Bruno Retailleau participera à la réunion."},
		{"underscore between the names", "Jean-Luc_Mélchon a qualifié la proposition d'ignoble.", "Jean-Luc Mélenchon",
			"Jean-Luc Mélenchon a qualifié la proposition d'ignoble."},
		{"in the middle of the text", "Selon lui, Karim Bouamane refuse d'être assigné.", "Karim Bouamrane",
			"Selon lui, Karim Bouamrane refuse d'être assigné."},
		{"spelt right", "Xavier Bertrand a affirmé cela.", "Xavier Bertrand", "Xavier Bertrand a affirmé cela."},
		{"accents and case are not slips", "edouard philippe a déclaré cela.", "Édouard Philippe", "edouard philippe a déclaré cela."},
		{"another person of the family", "Marion Le Pen a quitté le parti de Marine Le Pen.", "Marine Le Pen",
			"Marion Le Pen a quitté le parti de Marine Le Pen."},
		{"another first name", "Louis Sarkozy soutient la liste.", "Nicolas Sarkozy", "Louis Sarkozy soutient la liste."},
		{"a short word is another word", "Louis Alot a parlé.", "Louis Aliot", "Louis Alot a parlé."},
		{"a one-word subject", "Renaisance propose une taxe.", "Renaissance", "Renaisance propose une taxe."},
		{"no name in the text", "Le RN propose une exonération.", "Jordan Bardella", "Le RN propose une exonération."},
	}
	for _, c := range cases {
		if got := repairSubjectSpelling(c.fact, c.subject); got != c.want {
			t.Errorf("%s:\n got  %q\n want %q", c.name, got, c.want)
		}
	}
}
