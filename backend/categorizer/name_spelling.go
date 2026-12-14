package categorizer

import (
	"strings"
	"unicode"

	"digital-mirror/backend/util"

	"golang.org/x/text/unicode/norm"
)

// maxNameSlips is how many letters of a name may be wrong for the text to
// still be read as that name.
const maxNameSlips = 2

// minSlippedWord is the shortest word a slip is repaired in: a shorter word
// two letters away is another word.
const minSlippedWord = 5

// repairSubjectSpelling writes the subject's name as subject_entity spells it
// where the fact text misspells it: « Xavier Bertand », « Karim Bouamane »,
// « Raphaël Gluksmann » (11 stored facts on 2026-12-14). A name is read as
// misspelt when it has the subject's number of words, the first one exact,
// and at most maxNameSlips wrong letters in the others. The first name
// anchors the reading: « Marion Le Pen » is another person than Marine Le
// Pen. A one-word subject is left alone: nothing anchors it.
func repairSubjectSpelling(fact, subject string) string {
	want := strings.Fields(subject)
	if len(want) < 2 {
		return fact
	}
	wantFolded := make([]string, len(want))
	for i, w := range want {
		wantFolded[i] = foldWord(w)
	}
	words := nameWords(fact)
	for i := 0; i+len(want) <= len(words); i++ {
		slips := 0
		if foldWord(fact[words[i].start:words[i].end]) != wantFolded[0] {
			continue
		}
		for j := range want {
			got := foldWord(fact[words[i+j].start:words[i+j].end])
			switch d := util.LevenshteinDistance(got, wantFolded[j]); {
			case d == 0:
			case len([]rune(got)) < minSlippedWord || []rune(got)[0] != []rune(wantFolded[j])[0]:
				slips = maxNameSlips + 1
			default:
				slips += d
			}
		}
		if slips == 0 || slips > maxNameSlips {
			continue
		}
		return fact[:words[i].start] + subject + fact[words[i+len(want)-1].end:]
	}
	return fact
}

type wordSpan struct{ start, end int }

// nameWords gives the words of a text as a name is written: letters, with
// the hyphens and apostrophes inside them.
func nameWords(s string) []wordSpan {
	var out []wordSpan
	start := -1
	for i, r := range s {
		inWord := unicode.IsLetter(r) || (start >= 0 && (r == '-' || r == '\'' || r == '’'))
		if inWord && start < 0 {
			start = i
		}
		if !inWord && start >= 0 {
			out = append(out, wordSpan{start, i})
			start = -1
		}
	}
	if start >= 0 {
		out = append(out, wordSpan{start, len(s)})
	}
	return out
}

// foldWord gives a word in lower case without its accents.
func foldWord(s string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(strings.ToLower(s)) {
		if !unicode.Is(unicode.Mn, r) {
			b.WriteRune(r)
		}
	}
	return strings.TrimRight(b.String(), "-'’")
}
