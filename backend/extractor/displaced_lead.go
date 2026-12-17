package extractor

import (
	"html"
	"regexp"
	"strings"
)

// A page of a news site lists other articles under its own (a card with a
// headline and a summary, "Dans la même thématique"). On some pages the
// extractor puts the summary of such a card first, before the article's
// body: an old page of publicsenat.fr whose body is not in an <article>
// element opens with the summary of the article of the day it was read. The
// fact extractor then dates the news of 2026 at the page's date of 2021
// (audit of 2026-12-17: 217 facts on 127 pages, one false contradiction).
// The page's title is not in that text, so stripLeadBeforeTitle keeps it.
//
// The summary is told apart by its place: in the page it comes after the
// body, and in the extracted text it comes before.

var (
	htmlDropBlocks = regexp.MustCompile(`(?is)<(script|style|noscript|svg|template)\b.*?</(script|style|noscript|svg|template)>`)
	htmlTags       = regexp.MustCompile(`(?s)<[^>]*>`)
	sentenceEnd    = regexp.MustCompile(`[.!?…»"”]\s+`)
)

// displacedLeadProbe is how many runes of a sentence are looked up in the
// page: enough to be unique, short enough to end before most inline tags.
const displacedLeadProbe = 48

// displacedLeadMinFollow is how many sentences of the text after the cut
// must sit before the lead in the page for the cut to be trusted.
const displacedLeadMinFollow = 3

// stripDisplacedLead drops the first sentences of content when, in the page,
// they come after the sentences that follow them. It returns content
// unchanged when the page does not show that, and it never drops more than
// leadTrimMaxPrefix bytes.
func stripDisplacedLead(content string, page []byte) string {
	text := pageText(page)
	if text == "" {
		return content
	}
	sentences := splitSentences(content)
	if len(sentences) < displacedLeadMinFollow+1 {
		return content
	}
	pos := make([]int, len(sentences)) // -1: not found in the page
	for i, s := range sentences {
		pos[i] = strings.Index(text, probe(s.text))
	}
	if pos[0] < 0 {
		return content
	}
	// The cut is before the first sentence the page holds ahead of the lead.
	cut := -1
	for i := 1; i < len(sentences); i++ {
		if sentences[i].start > leadTrimMaxPrefix {
			break
		}
		if pos[i] >= 0 && pos[i] < pos[0] {
			cut = i
			break
		}
	}
	if cut < 0 {
		return content
	}
	// Every sentence of the lead the page holds comes after the cut point,
	// and the text after the cut comes before the lead: a few sentences at
	// least, and most of those found.
	lowestLead := pos[0]
	for i := 1; i < cut; i++ {
		if pos[i] >= 0 && pos[i] < lowestLead {
			lowestLead = pos[i]
		}
	}
	if lowestLead < pos[cut] {
		return content
	}
	before, found := 0, 0
	for i := cut; i < len(sentences); i++ {
		if pos[i] < 0 {
			continue
		}
		found++
		if pos[i] < lowestLead {
			before++
		}
	}
	if before < displacedLeadMinFollow || before*2 < found {
		return content
	}
	return strings.TrimSpace(content[sentences[cut].start:])
}

// pageText is the text of the page's body in the order of the document:
// no scripts, no tags, entities decoded, one space between words.
func pageText(page []byte) string {
	s := string(page)
	if i := strings.Index(strings.ToLower(s), "<body"); i >= 0 {
		s = s[i:]
	}
	s = htmlDropBlocks.ReplaceAllString(s, " ")
	s = htmlTags.ReplaceAllString(s, " ")
	return strings.Join(strings.Fields(html.UnescapeString(s)), " ")
}

type sentence struct {
	start int // byte offset in the content
	text  string
}

// splitSentences cuts the content after each sentence end followed by a
// space. Short pieces (an initial, "M.") are too short to look up and stay
// with the sentence before them.
func splitSentences(content string) []sentence {
	var out []sentence
	start := 0
	for _, m := range sentenceEnd.FindAllStringIndex(content, -1) {
		if len([]rune(strings.TrimSpace(content[start:m[1]]))) < displacedLeadProbe {
			continue
		}
		out = append(out, sentence{start: start, text: content[start:m[1]]})
		start = m[1]
	}
	if rest := strings.TrimSpace(content[start:]); len([]rune(rest)) >= displacedLeadProbe {
		out = append(out, sentence{start: start, text: content[start:]})
	}
	return out
}

// probe is the start of a sentence as the page would hold it.
func probe(s string) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > displacedLeadProbe {
		r = r[:displacedLeadProbe]
	}
	return string(r)
}

// LeadBefore returns how many bytes of stored come before the text that
// clean starts with, 0 when stored starts with it, when it does not hold it,
// or when more than leadTrimMaxPrefix bytes come before. It repairs a text
// stored with a displaced lead: clean is the same page read again.
func LeadBefore(stored, clean string) int {
	head := []rune(strings.Join(strings.Fields(clean), " "))
	if len(head) < 2*displacedLeadProbe {
		return 0
	}
	i := strings.Index(stored, string(head[:2*displacedLeadProbe]))
	if i <= 0 || i > leadTrimMaxPrefix {
		return 0
	}
	return i
}
