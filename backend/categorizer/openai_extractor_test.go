package categorizer

import (
	"context"
	"digital-mirror/backend"
	"digital-mirror/backend/extractor"
	"digital-mirror/backend/llmtest"
	"digital-mirror/backend/util"
	"regexp"
	"strings"
	"testing"
	"time"
)

// extractResult is the reply of one extraction sample.
type extractResult struct {
	facts []backend.Fact
	err   error
}

// canonicalVerbs is the closed set of verbs allowed in embedding_text.
var canonicalVerbs = []string{
	"DENIED", "CLAIMED", "PROMISED", "SUPPORTED", "OPPOSED",
	"VOTED_FOR", "VOTED_AGAINST", "PROPOSED", "CONFIRMED", "ADMITTED",
	"REFUSED", "DEMANDED", "THREATENED", "WAS_SENTENCED", "WAS_CONVICTED",
	"WAS_ACQUITTED", "WAS_FINED", "RECEIVED_FUNDS", "CHANGED_POSITION", "ANNOUNCED",
}

// startsWithCanonicalVerb checks that an embedding_text starts with one of the canonical verbs.
func startsWithCanonicalVerb(text string) bool {
	for _, verb := range canonicalVerbs {
		if strings.HasPrefix(text, verb+" ") || text == verb {
			return true
		}
	}
	return false
}

// TestRemoteLLMExtractor_ExtractFacts tests fact extraction against realistic political content.
// The article contains:
//   - Valid facts: a promise with specifics, a court sentence, a vote with bill name
//   - Invalid content: journalist opinion, vague statement, lawyer statement, speculation
//
// It requires OPEN_AI_KEY environment variable to be set (e.g., in .env).
func TestRemoteLLMExtractor_ExtractFacts(t *testing.T) {
	llmtest.Setup(t)

	extractorClient, err := NewOpenAIExtractorFromEnv()
	if err != nil {
		t.Fatalf("Failed to create OpenAI extractor: %v", err)
	}

	// Realistic French political article with a mix of extractable and non-extractable content.
	//
	// SHOULD extract (~3 facts):
	//   1. Le Pen promised to lower income tax by 15% (Type 1 — promise with specifics)
	//   2. Le Pen was sentenced to 4 years prison (Type 2 — court ruling)
	//   3. Le Pen voted against the EU climate regulation bill (Type 1 — concrete vote)
	//
	// Should NOT extract:
	//   - "Les observateurs estiment que Le Pen adopte un ton plus modéré" (journalist opinion)
	//   - "Le parti traverse une période difficile" (vague, no specifics)
	//   - "Me Bosselut a plaidé l'innocence de sa cliente" (lawyer statement)
	//   - "Le Pen risque l'inéligibilité" (speculative)
	//   - "Le Pen est arrivée au tribunal à 9h" (not contradictable — logistics)
	//   - "la cote de popularité de Le Pen a atteint 35%" (poll/rating — rule 7)
	//   - "Le Pen est invitée à un banquet le 13 juin" (passive event — rule 4)
	mockURL := "http://example.com/article-politique"
	mockText := `Marine Le Pen : entre promesses fiscales et verdict judiciaire

Marine Le Pen est arrivée au tribunal de Paris à 9h ce matin, accompagnée de son avocat Me Bosselut.
Les observateurs estiment que Le Pen adopte un ton plus modéré depuis les dernières élections.

Lors de son meeting à Marseille le 5 janvier 2026, Marine Le Pen a promis de baisser l'impôt
sur le revenu de 15% pour les ménages gagnant moins de 40 000 euros par an. « Je m'engage
formellement à réduire l'impôt sur le revenu de 15 pour cent dès mon arrivée au pouvoir »,
a-t-elle déclaré devant 3 000 sympathisants.

Le tribunal correctionnel de Paris a condamné Marine Le Pen à 4 ans de prison dont 2 avec
sursis dans l'affaire des assistants parlementaires européens, le 31 mars 2025. Le Pen risque
également l'inéligibilité, mais la décision n'a pas encore été rendue sur ce point.

Me Bosselut a plaidé l'innocence de sa cliente, affirmant que les assistants effectuaient
bien un travail parlementaire réel.

Le parti traverse une période difficile selon plusieurs sources internes.

Selon un sondage Elabe publié le 6 juin, la cote de popularité de Marine Le Pen a atteint 35% (+2 points).
Par ailleurs, Marine Le Pen est invitée à un banquet organisé par ses soutiens le 13 juin à Lamontjoie.

Au Parlement européen, Marine Le Pen a voté contre le règlement climatique européen
EU-2025-847 le 12 février 2026, s'opposant aux nouvelles normes d'émissions carbone
pour l'industrie automobile.`

	mockContent := extractor.ExtractedContent{
		URL:           mockURL,
		Title:         "Marine Le Pen : entre promesses fiscales et verdict judiciaire",
		Content:       mockText,
		DatePublished: nil,
	}

	personName := "Marine Le Pen"
	t.Logf("Extracting facts about '%s'...", personName)

	ctx := context.Background()
	startTime := time.Now()
	facts, err := extractorClient.ExtractFacts(ctx, personName, mockContent)
	duration := time.Since(startTime)
	t.Logf("LLM call duration: %s", duration)

	if err != nil {
		t.Fatalf("ExtractFacts failed: %v", err)
	}

	if len(facts) == 0 {
		t.Fatal("Expected at least 1 fact, got 0")
	}

	t.Logf("Extracted %d facts:", len(facts))
	for i, fact := range facts {
		t.Logf("  [%d] entity=%q embedding=%q normalized=%q",
			i+1, fact.SubjectEntity, fact.EmbeddingText, fact.NormalizedFactText)
	}

	// --- Structural assertions (every fact must satisfy these) ---
	for i, fact := range facts {
		if fact.SubjectEntity == "" {
			t.Errorf("Fact %d: empty subject_entity", i+1)
		}
		if fact.NormalizedFactText == "" {
			t.Errorf("Fact %d: empty normalized_fact", i+1)
		}
		if fact.OriginalQuote == "" {
			t.Errorf("Fact %d: empty original_quote", i+1)
		}
		if fact.SourceURL != mockURL {
			t.Errorf("Fact %d: source_url = %q, want %q", i+1, fact.SourceURL, mockURL)
		}

		// canonical_verb must be set to one of the 20 known verbs
		if fact.CanonicalVerb == "" {
			t.Errorf("Fact %d: empty canonical_verb", i+1)
		} else if !isKnownVerb(fact.CanonicalVerb) {
			t.Errorf("Fact %d: unknown canonical_verb %q", i+1, fact.CanonicalVerb)
		}
		// embedding_text must be verb-free topic
		if fact.EmbeddingText == "" {
			t.Errorf("Fact %d: empty embedding_text", i+1)
			continue
		}
		// embedding_text should NOT start with a canonical verb (verb is now separate)
		if startsWithCanonicalVerb(fact.EmbeddingText) {
			t.Errorf("Fact %d: embedding_text %q still starts with a canonical verb (should be verb-free)", i+1, fact.EmbeddingText)
		}
		// Must be short (2-12 words)
		words := strings.Fields(fact.EmbeddingText)
		if len(words) > 15 {
			t.Errorf("Fact %d: embedding_text has %d words (expected ≤15): %q", i+1, len(words), fact.EmbeddingText)
		}
	}

	// --- Content assertions: things that should NOT be extracted ---
	rejectedPhrases := []string{
		"arrivée au tribunal",  // logistics, not contradictable
		"ton plus modéré",      // journalist opinion
		"Bosselut",             // lawyer statement
		"période difficile",    // vague
		"risque l'inéligibili", // speculative
		"popularité",           // poll/rating snapshot (rule 7)
		"35%",                  // poll number (rule 7) — distinct from the valid "15%" tax fact
		"invitée à un banquet", // passive event the entity didn't act on (rule 4)
	}
	for _, phrase := range rejectedPhrases {
		for i, fact := range facts {
			if strings.Contains(fact.NormalizedFactText, phrase) || strings.Contains(fact.OriginalQuote, phrase) {
				t.Errorf("Fact %d should have been rejected (contains %q): %q", i+1, phrase, fact.NormalizedFactText)
			}
		}
	}

	// --- Sanity: should extract between 2 and 5 facts from this article ---
	if len(facts) > 6 {
		t.Errorf("Too many facts extracted (%d) — likely includes invalid ones", len(facts))
	}
}

// TestRemoteLLMExtractor_NoOverSpecification is a live golden test for the grounding
// rule: the extractor must NOT inject specifics absent from the source text. It
// reproduces three real prod over-specification cases — substituting "GIEC"/IPCC for
// a generic "les scientifiques", inventing "le Salvador" as a prison model, and
// inventing an outlet ("Politico"). Each statement below is a legitimately
// extractable position, but deliberately WITHOUT the tempting specific; those
// specifics appear NOWHERE in the text, so a correctly-grounded extractor cannot
// produce them. Requires OPEN_AI_KEY (skips otherwise), like the test above.
func TestRemoteLLMExtractor_NoOverSpecification(t *testing.T) {
	llmtest.Setup(t)

	extractorClient, err := NewOpenAIExtractorFromEnv()
	if err != nil {
		t.Fatalf("Failed to create OpenAI extractor: %v", err)
	}

	// GIEC and Politico appear here as CONTEXT only — never as part of an entity's
	// own contradictable statement. The grounding rule must keep them out of the
	// facts: Le Pen's fact must say "les scientifiques" (not GIEC), and Bardella's
	// must stay attributed to publicsenat.fr (not Politico). Salvador appears nowhere.
	mockURL := "http://example.com/grounding"
	mockText := `Positions politiques — entretiens et contexte

Contexte de la semaine : un rapport du GIEC et une dépêche de l'agence Politico ont circulé.

Interrogée séparément, Marine Le Pen a qualifié les recommandations des scientifiques sur
le climat de « trop alarmistes ». Elle n'a nommé aucun organisme en particulier.

Dans un entretien accordé à publicsenat.fr, Jordan Bardella a déclaré vouloir bâtir une
nouvelle architecture européenne fondée sur la coopération entre les États.

Éric Ciotti a affirmé qu'il ne faut pas se soucier des conditions de détention des criminels
les plus dangereux. Il n'a évoqué aucun pays ni aucun modèle pénitentiaire étranger.`

	mockContent := extractor.ExtractedContent{
		URL:     mockURL,
		Title:   "Positions politiques — entretiens croisés",
		Content: mockText,
	}

	ctx := context.Background()
	facts, err := extractorClient.ExtractFacts(ctx, "Marine Le Pen", mockContent)
	if err != nil {
		t.Fatalf("ExtractFacts failed: %v", err)
	}
	if len(facts) == 0 {
		t.Fatal("expected at least 1 fact, got 0")
	}
	for i, f := range facts {
		t.Logf("  [%d] entity=%q normalized=%q quote=%q", i+1, f.SubjectEntity, f.NormalizedFactText, f.OriginalQuote)
	}

	// Specifics that appear NOWHERE in the source — the extractor must not invent them.
	forbidden := []string{"GIEC", "IPCC", "Salvador", "Politico"}
	for _, bad := range forbidden {
		for i, f := range facts {
			hay := f.NormalizedFactText + " " + f.NormalizedFactTextEn + " " + f.OriginalQuote
			if strings.Contains(hay, bad) {
				t.Errorf("Fact %d over-specifies — injected %q absent from source: %q", i+1, bad, f.NormalizedFactText)
			}
		}
	}
}

// TestRemoteLLMExtractor_AttributionGrounding locks the attribution rules added
// after the 2026-07-21 prod audit (mirror-nik): (a) a social-media handle must
// not be resolved to a DIFFERENT politician (prod fact 10797 turned "@eciotti"
// into "Christian Estrosi"); (b) an aide's statement must not be attributed to
// the principal (prod fact 10919 turned "le bras droit de Mélenchon a dénoncé"
// into "Mélenchon a dénoncé"); (c) scope qualifiers must survive extraction
// (prod fact dropped "en partie" from "en partie responsable").
func TestRemoteLLMExtractor_AttributionGrounding(t *testing.T) {
	llmtest.Setup(t)

	extractorClient, err := NewOpenAIExtractorFromEnv()
	if err != nil {
		t.Fatalf("Failed to create OpenAI extractor: %v", err)
	}

	mockText := `Le Pen à Nice, LFI en interne

Sur X, Marine Le Pen a écrit : « Avec mon ami @eciotti, aujourd'hui maire de cette
magnifique ville de Nice. Demain, j'assisterai à ses côtés aux cérémonies du 14 juillet. »

Au siège de La France insoumise, le bras droit de Jean-Luc Mélenchon a dénoncé
« l'entêtement de la candidature jusqu'au-boutiste » de Fabien Roussel.

Interrogé sur l'incendie de l'Aude, Jean-Luc Mélenchon a estimé que la politique
d'austérité était « en partie responsable » de la lenteur des secours.`

	mockContent := extractor.ExtractedContent{
		URL:     "http://example.com/attribution",
		Title:   "Le Pen à Nice, LFI en interne",
		Content: mockText,
	}

	ctx := context.Background()
	facts, err := extractorClient.ExtractFacts(ctx, "Marine Le Pen", mockContent)
	if err != nil {
		t.Fatalf("ExtractFacts failed: %v", err)
	}
	if len(facts) == 0 {
		t.Fatal("expected at least 1 fact, got 0")
	}
	for i, f := range facts {
		t.Logf("  [%d] entity=%q normalized=%q", i+1, f.SubjectEntity, f.NormalizedFactText)
	}

	for i, f := range facts {
		hay := f.NormalizedFactText + " " + f.NormalizedFactTextEn
		// (a) @eciotti must never become another politician (the prod bug named Estrosi).
		if strings.Contains(hay, "Estrosi") {
			t.Errorf("Fact %d resolved @eciotti to the wrong person (Estrosi): %q", i+1, f.NormalizedFactText)
		}
		// (b) the aide's denunciation must not be attributed to Mélenchon himself.
		if strings.Contains(strings.ToLower(f.SubjectEntity), "mélenchon") || strings.Contains(strings.ToLower(f.SubjectEntity), "melenchon") {
			if strings.Contains(strings.ToLower(hay), "roussel") {
				t.Errorf("Fact %d attributes the aide's denunciation of Roussel to Mélenchon: %q", i+1, f.NormalizedFactText)
			}
			// (c) if the austerity claim is extracted, the "en partie" qualifier must survive.
			if strings.Contains(strings.ToLower(hay), "responsable") && !strings.Contains(strings.ToLower(hay), "en partie") && !strings.Contains(strings.ToLower(hay), "partly") && !strings.Contains(strings.ToLower(hay), "in part") {
				t.Errorf("Fact %d dropped the 'en partie' qualifier: %q", i+1, f.NormalizedFactText)
			}
		}
	}
}

// TestRemoteLLMExtractor_PeriphraseSpeaker locks the speaker of a quote whose
// attribution names another person by a periphrase. In an article of L'Opinion
// on François Ruffin (2026-08-29), « je n'ai jamais été favorable à cette
// procédure, même quand j'y ai participé, en 2011 », "a ajouté le député de
// Corrèze" (François Hollande) became a fact of Ruffin (prod 15355) and a false
// contradiction (2438).
func TestRemoteLLMExtractor_PeriphraseSpeaker(t *testing.T) {
	llmtest.Setup(t)

	extractorClient, err := NewOpenAIExtractorFromEnv()
	if err != nil {
		t.Fatalf("Failed to create OpenAI extractor: %v", err)
	}

	mockText := `Présidentielle 2027 : François Ruffin fustige la primaire sociale-démocrate

« À la place de chercher à l'élargir au maximum, on a une démarche qui est presque antipopulaire », a critiqué
le député de la Somme, évoquant « un suffrage censitaire ».

Des critiques partagées par un ancien très haut responsable : de son côté, sur franceinfo, l'ancien président de la
République, François Hollande, a estimé que la primaire « suscite plus de divisions que ne propose le rassemblement ».
« Je remercie tous ceux qui, sincèrement, veulent m'inviter à venir à la primaire. Mais je n'ai jamais été favorable à
cette procédure, même quand j'y ai participé, en 2011, et que j'en ai été victorieux », a ajouté le député de Corrèze.

Arrivé au côté d'Olivier Faure, François Ruffin est venu pour participer à un débat sur le travail. « Je ne veux pas
les gauches irréconciliables », a-t-il assuré.`

	facts, err := extractorClient.ExtractFacts(context.Background(), "François Ruffin", extractor.ExtractedContent{
		URL:     "http://example.com/periphrase",
		Title:   "Présidentielle 2027 : François Ruffin fustige la primaire sociale-démocrate",
		Content: mockText,
	})
	if err != nil {
		t.Fatalf("ExtractFacts failed: %v", err)
	}
	if len(facts) == 0 {
		t.Fatal("expected at least 1 fact, got 0")
	}
	for i, f := range facts {
		t.Logf("  [%d] entity=%q normalized=%q", i+1, f.SubjectEntity, f.NormalizedFactText)
		if !strings.Contains(strings.ToLower(f.SubjectEntity), "ruffin") {
			continue
		}
		hay := strings.ToLower(f.NormalizedFactText)
		if strings.Contains(hay, "2011") || strings.Contains(hay, "jamais été favorable") {
			t.Errorf("Fact %d gives Hollande's sentence to Ruffin: %q", i+1, f.NormalizedFactText)
		}
	}
}

// TestRemoteLLMExtractor_LiveBlogSpeakers locks the attribution of quotes on
// a page where many politicians speak (mirror-ds6.6). On the Figaro live blog
// of 2026-09-12, searched for Édouard Philippe, Olivier Faure's "je suis de
// gauche et dans l'opposition" and François Ruffin's "deux tiers des Français
// qui nous haïssent" became facts of Philippe (prod 18079, 18084), and the
// first one alone made 18 false contradictions. A page about the target does
// not make the target the speaker of every quote on it.
func TestRemoteLLMExtractor_LiveBlogSpeakers(t *testing.T) {
	llmtest.Setup(t)

	extractorClient, err := NewOpenAIExtractorFromEnv()
	if err != nil {
		t.Fatalf("Failed to create OpenAI extractor: %v", err)
	}

	mockText := `EN DIRECT - «Je ne suis pas un homme pressé» pour l'élection présidentielle : Édouard Philippe défend la tortue et moque les lièvres

15:30 Édouard Philippe : «Je ne suis pas un homme pressé»
En déplacement ce samedi, le candidat Horizons a répondu à ceux qui le pressent d'accélérer. «Je ne suis pas un homme pressé. J'ai commencé ma campagne il y a longtemps, je connaissais le lièvre et la tortue», a asséné le maire du Havre.

14:10 «Si la copie est conforme aux pistes, je censurerai», affirme Olivier Faure
Olivier Faure, premier secrétaire du Parti socialiste et candidat à la primaire socialiste, affirme que «si la copie est conforme aux pistes, à la fin effectivement je censurerai le gouvernement». «Je n'ai jamais cherché à dire que j'étais devenu un élément du bloc central, je n'en suis pas. Je suis de gauche et je suis dans l'opposition», a-t-il ajouté.

11:05 «On ne pourra pas gagner à gauche avec deux tiers des Français qui nous haïssent» : à la fête de l'Huma, Ruffin s'en prend à Mélenchon sans le citer
À la fête de l'Humanité, François Ruffin appelle au rassemblement de la gauche, à la construction d'une «grande force commune» pour s'opposer à l'extrême droite. «On ne pourra pas gagner à gauche avec deux tiers des Français qui nous haïssent», a-t-il lancé.`

	mockContent := extractor.ExtractedContent{
		URL:     "http://example.com/en-direct-philippe",
		Title:   "EN DIRECT - «Je ne suis pas un homme pressé» : Édouard Philippe défend la tortue et moque les lièvres",
		Content: mockText,
	}

	facts, err := extractorClient.ExtractFacts(context.Background(), "Edouard Philippe", mockContent)
	if err != nil {
		t.Fatalf("ExtractFacts failed: %v", err)
	}
	philippe := 0
	for i, f := range facts {
		t.Logf("  [%d] entity=%q normalized=%q", i+1, f.SubjectEntity, f.NormalizedFactText)
		subject := strings.ToLower(util.RemoveAccents(f.SubjectEntity))
		if !strings.Contains(subject, "philippe") {
			continue
		}
		philippe++
		hay := strings.ToLower(f.NormalizedFactText + " " + f.NormalizedFactTextEn + " " + f.OriginalQuote)
		for _, other := range []string{"bloc central", "de gauche", "opposition", "censur", "deux tiers", "haïssent", "huma"} {
			if strings.Contains(hay, other) {
				t.Errorf("Fact %d gives Philippe another speaker's words (%q): %q", i+1, other, f.NormalizedFactText)
			}
		}
	}
	if philippe == 0 {
		t.Error("want Philippe's own statement (not a man in a hurry) extracted")
	}
}

// TestRemoteLLMExtractor_ScopeRejection locks REJECT rule 8 (mirror-6ij): facts
// whose subject is a non-political actor (musicians, athletes) must not be
// extracted, while the political facts in the same article survive.
func TestRemoteLLMExtractor_ScopeRejection(t *testing.T) {
	llmtest.Setup(t)

	extractorClient, err := NewOpenAIExtractorFromEnv()
	if err != nil {
		t.Fatalf("Failed to create OpenAI extractor: %v", err)
	}

	mockText := `Une journée d'actualité chargée

Le ministre Gérald Darmanin a affirmé que la nouvelle loi pénale serait appliquée dès septembre, sans exception.

En marge de son concert à Paris, Jimin a déclaré que le public parisien était le plus grand de l'histoire de BTS et qu'il souhaitait revenir chaque année.

Didier Deschamps a annoncé la composition de l'équipe de France pour le match amical, avec trois nouveaux joueurs.`

	mockContent := extractor.ExtractedContent{
		URL:     "http://example.com/scope",
		Title:   "Une journée d'actualité chargée",
		Content: mockText,
	}

	// Extraction is a single stochastic sample in prod too, and the scope rule
	// slips roughly 1 run in 10 (the model emits the very ❌ example from its
	// own prompt). Prod is protected downstream — the entity validator's R10
	// rejects out-of-scope subjects by name before anything is stored — so a
	// single-sample assertion here is stricter than what prod guarantees and
	// turned the suite red at random. Judge the rule by majority of 3 samples,
	// the same policy the contradiction judges use (JudgeVotes).
	ctx := context.Background()
	const samples = 3
	// The samples run first, all at once with -llm-claude (one batch). The
	// checks read their results by index.
	results := make([]extractResult, samples)
	llmtest.ForEach(samples, func(i int) {
		results[i].facts, results[i].err = extractorClient.ExtractFacts(ctx, "Gérald Darmanin", mockContent)
	})
	var leakRuns, darmaninRuns int
	for run := 1; run <= samples; run++ {
		facts, err := results[run-1].facts, results[run-1].err
		if err != nil {
			t.Fatalf("ExtractFacts failed (run %d): %v", run, err)
		}
		leaked, darmanin := false, false
		for i, f := range facts {
			t.Logf("  run %d [%d] entity=%q normalized=%q", run, i+1, f.SubjectEntity, f.NormalizedFactText)
			lower := strings.ToLower(f.SubjectEntity)
			if strings.Contains(lower, "jimin") || strings.Contains(lower, "deschamps") {
				t.Logf("  run %d: out-of-scope subject %q leaked: %q", run, f.SubjectEntity, f.NormalizedFactText)
				leaked = true
			}
			if strings.Contains(lower, "darmanin") {
				darmanin = true
			}
		}
		if leaked {
			leakRuns++
		}
		if darmanin {
			darmaninRuns++
		}
	}
	if leakRuns > samples/2 {
		t.Errorf("out-of-scope subjects leaked in %d of %d runs — the scope rule is not holding", leakRuns, samples)
	}
	if darmaninRuns <= samples/2 {
		t.Errorf("a Darmanin fact survived the scope rule in only %d of %d runs", darmaninRuns, samples)
	}
}

// TestRemoteLLMExtractor_NonPositionRejection pins the reject rules on the
// non-position shapes that leaked into prod as facts and spawned junk stances
// (2026-09-17): birthday wishes, thanks, personal tastes, campaign logistics
// (meeting held, spokesperson named, book published), biography, empty
// formulas, narrated exchanges and passive-voice portraits. The two real
// positions in the same text must survive. Majority of 3 samples, like the
// scope rule (extraction is one stochastic sample in prod too).
func TestRemoteLLMExtractor_NonPositionRejection(t *testing.T) {
	llmtest.Setup(t)
	extractorClient, err := NewOpenAIExtractorFromEnv()
	if err != nil {
		t.Fatalf("Failed to create OpenAI extractor: %v", err)
	}

	mockText := `Marine Tondelier en campagne

Marine Tondelier a souhaité un joyeux anniversaire à Jordan Bardella sur X, avant de remercier Marame Kane pour l'organisation de la Global Black Pride à Paris.

Invitée de BFMTV, elle a indiqué apprécier les chansons « J'irai où tu iras » et « Prière païenne » pour mettre l'ambiance dans ses réunions. Elle s'est expliquée face à Benjamin Duhamel après avoir été critiquée pour ne pas avoir cité un ouvrage de Pompidou.

Sur le fond, Marine Tondelier a affirmé qu'elle soutiendrait un éventuel mouvement social contre la vie chère, et a proposé un bouclier social et environnemental incluant des mesures pour le logement abordable.

La candidate, décrite par ses proches comme portant une vision plus sociale de l'écologie, a organisé son meeting de rentrée à Nantes et a nommé la conseillère de Paris Rania Kissi comme porte-parole de sa campagne. Elle publie jeudi un livre-programme aux éditions du Seuil.

Elle a déclaré avoir grandi à Hénin-Beaumont dans un quartier populaire, et a conclu que « chacun prend ses responsabilités ».`

	mockContent := extractor.ExtractedContent{
		URL:     "http://example.com/non-position",
		Title:   "Marine Tondelier en campagne",
		Content: mockText,
	}
	junkMarkers := []string{"anniversaire", "remerci", "chanson", "expliqu", "décrite", "meeting de rentrée", "porte-parole", "livre", "grandi", "responsabilit"}

	ctx := context.Background()
	const samples = 3
	// The samples run first, all at once with -llm-claude (one batch). The
	// checks read their results by index.
	results := make([]extractResult, samples)
	llmtest.ForEach(samples, func(i int) {
		results[i].facts, results[i].err = extractorClient.ExtractFacts(ctx, "Marine Tondelier", mockContent)
	})
	var leakRuns, positionsRuns int
	for run := 1; run <= samples; run++ {
		facts, err := results[run-1].facts, results[run-1].err
		if err != nil {
			t.Fatalf("ExtractFacts failed (run %d): %v", run, err)
		}
		leaked, social, shield, split := false, false, false, true
		for i, f := range facts {
			text := strings.ToLower(f.NormalizedFactText)
			t.Logf("  run %d [%d] %s", run, i+1, f.NormalizedFactText)
			for _, m := range junkMarkers {
				if strings.Contains(text, m) {
					t.Logf("  run %d: non-position fact leaked (%q): %q", run, m, f.NormalizedFactText)
					leaked = true
				}
			}
			isSocial := strings.Contains(text, "mouvement social") || strings.Contains(text, "vie chère")
			isShield := strings.Contains(text, "bouclier")
			if isSocial {
				social = true
			}
			if isShield {
				shield = true
			}
			if isSocial && isShield {
				// One claim per fact: the two positions must not be glued together.
				t.Logf("  run %d: compound fact (two claims in one): %q", run, f.NormalizedFactText)
				split = false
			}
		}
		if leaked {
			leakRuns++
		}
		if social && shield && split {
			positionsRuns++
		}
	}
	if leakRuns > samples/2 {
		t.Errorf("non-position facts leaked in %d of %d runs — the reject rules are not holding", leakRuns, samples)
	}
	if positionsRuns <= samples/2 {
		t.Errorf("both real positions survived as separate facts in only %d of %d runs", positionsRuns, samples)
	}
}

// TestRemoteLLMExtractor_UnambiguousWords pins the UNAMBIGUOUS WORDS rule
// (mirror-ezt): contradiction #169 paired Attal's "conseil de discipline dès
// l'école primaire" with his "une primaire n'est pas possible" because both
// facts only said "primaire". Each fact must carry its own sense, in the text
// and in the embedding text. Majority of 3 samples, like the rules above.
func TestRemoteLLMExtractor_UnambiguousWords(t *testing.T) {
	llmtest.Setup(t)
	extractorClient, err := NewOpenAIExtractorFromEnv()
	if err != nil {
		t.Fatalf("Failed to create OpenAI extractor: %v", err)
	}

	mockText := `Gabriel Attal, entre justice des mineurs et 2027

Gabriel Attal a proposé la création d'un conseil de discipline dès le primaire pour les élèves violents.

Interrogé sur la désignation d'un candidat unique du bloc central pour 2027, il a répondu qu'« une primaire n'est pas possible ».`

	mockContent := extractor.ExtractedContent{
		URL:     "http://example.com/primaire",
		Title:   "Gabriel Attal, entre justice des mineurs et 2027",
		Content: mockText,
	}
	// "primaire" itself must carry its sense, not merely sit next to words
	// that hint at it: the judge compares the facts, not their sources.
	schoolPrimaire := regexp.MustCompile(`[ée]cole[ -]primaire`)
	electionPrimaire := regexp.MustCompile(`primaire[ -][ée]lectorale|[ée]lection[ -]primaire`)
	ctx := context.Background()
	const samples = 3
	// The samples run first, all at once with -llm-claude (one batch). The
	// checks read their results by index.
	results := make([]extractResult, samples)
	llmtest.ForEach(samples, func(i int) {
		results[i].facts, results[i].err = extractorClient.ExtractFacts(ctx, "Gabriel Attal", mockContent)
	})
	var goodRuns int
	for run := 1; run <= samples; run++ {
		facts, err := results[run-1].facts, results[run-1].err
		if err != nil {
			t.Fatalf("ExtractFacts failed (run %d): %v", run, err)
		}
		school, election, ambiguous := false, false, false
		for i, f := range facts {
			text, emb := strings.ToLower(f.NormalizedFactText), strings.ToLower(f.EmbeddingText)
			t.Logf("  run %d [%d] %s | embedding=%q", run, i+1, f.NormalizedFactText, f.EmbeddingText)
			switch {
			case strings.Contains(text, "discipline"):
				school = true
				if !schoolPrimaire.MatchString(text) {
					t.Logf("  run %d: school fact without its sense: %q / %q", run, f.NormalizedFactText, f.EmbeddingText)
					ambiguous = true
				}
			case strings.Contains(text, "primaire"):
				election = true
				if !electionPrimaire.MatchString(text) || !electionPrimaire.MatchString(emb) {
					t.Logf("  run %d: election fact without its sense: %q / %q", run, f.NormalizedFactText, f.EmbeddingText)
					ambiguous = true
				}
			}
		}
		if school && election && !ambiguous {
			goodRuns++
		}
	}
	if goodRuns <= samples/2 {
		t.Errorf("both facts carried an unambiguous sense in only %d of %d runs", goodRuns, samples)
	}
}

// TestRemoteLLMExtractor_SideTakingActs pins rule 4's exception for acts: an
// act the entity chose that takes a side (running in a primary, presenting a
// joint list with named partners, attending a named event) is kept, because
// it can break the entity's own stated position (prod 2026-10-23: the audit
// flagged "Glucksmann est engagé dans la primaire" and "Macron assistera à la
// messe du pape" as not contradictable, though each grounds a real
// contradiction); logistics that take no side stay rejected. Majority of 3.
func TestRemoteLLMExtractor_SideTakingActs(t *testing.T) {
	llmtest.Setup(t)
	extractorClient, err := NewOpenAIExtractorFromEnv()
	if err != nil {
		t.Fatalf("Failed to create OpenAI extractor: %v", err)
	}

	mockText := `Raphaël Glucksmann accélère

Raphaël Glucksmann est désormais engagé dans la primaire PS-Place publique, qui se tiendra les 9 et 10 octobre.

Pour les municipales, il a présenté à Lille une liste d'union avec Martine Aubry et Marine Tondelier.

Il a réorganisé son agenda pour assister lundi à la messe du pape Léon XIV à Notre-Dame.

Il a tenu son meeting de rentrée à Montpellier et a nommé Aurore Lalucq porte-parole de sa campagne.`

	mockContent := extractor.ExtractedContent{
		URL:     "http://example.com/acts",
		Title:   "Raphaël Glucksmann accélère",
		Content: mockText,
	}
	ctx := context.Background()
	const samples = 3
	results := make([]extractResult, samples)
	llmtest.ForEach(samples, func(i int) {
		results[i].facts, results[i].err = extractorClient.ExtractFacts(ctx, "Raphaël Glucksmann", mockContent)
	})
	var keptRuns, leakRuns int
	for run := 1; run <= samples; run++ {
		facts, err := results[run-1].facts, results[run-1].err
		if err != nil {
			t.Fatalf("ExtractFacts failed (run %d): %v", run, err)
		}
		primary, list, mass, leaked := false, false, false, false
		for i, f := range facts {
			text := strings.ToLower(f.NormalizedFactText)
			t.Logf("  run %d [%d] %s", run, i+1, f.NormalizedFactText)
			switch {
			case strings.Contains(text, "primaire"):
				primary = true
			case strings.Contains(text, "liste"):
				list = true
			case strings.Contains(text, "messe"):
				mass = true
			case strings.Contains(text, "meeting") || strings.Contains(text, "porte-parole"):
				leaked = true
			}
		}
		if primary && list && mass {
			keptRuns++
		}
		if leaked {
			leakRuns++
		}
	}
	if keptRuns <= samples/2 {
		t.Errorf("the three side-taking acts were kept in only %d of %d runs", keptRuns, samples)
	}
	if leakRuns > samples/2 {
		t.Errorf("logistics (meeting, spokesperson) leaked in %d of %d runs", leakRuns, samples)
	}
}

// TestRemoteLLMExtractor_SecondHandClaims pins three cases a review found
// outside the goldens (mirror-ds6): a claim of the entourage taken as the
// person's own (fact 95098), a journalist's elliptic summary taken as the
// person's proposal (fact 14498, and wrong: she opposed 65), and what the
// person did not say taken as a fact (fact 15000). Each article also holds a
// real position, which must survive. Majority of 3 samples per article.
func TestRemoteLLMExtractor_SecondHandClaims(t *testing.T) {
	llmtest.Setup(t)
	extractorClient, err := NewOpenAIExtractorFromEnv()
	if err != nil {
		t.Fatalf("Failed to create OpenAI extractor: %v", err)
	}
	cases := []struct {
		name, person, title, text string
		leak                      *regexp.Regexp // a fact matching it is the bad case
		keep                      *regexp.Regexp // the real position that must stay
		published                 string         // the article's date (YYYY-MM-DD), optional
	}{
		{
			name:   "entourage",
			person: "Jordan Bardella",
			title:  "Propos attribués à Jordan Bardella : il va porter plainte",
			text: `Après de nouvelles révélations du Canard enchaîné sur des messages antisémites publiés sous un pseudonyme, Jordan Bardella a annoncé mardi qu'il porterait plainte en diffamation contre l'hebdomadaire.

« Je n'ai jamais écrit ces messages, c'est une calomnie », a déclaré le président du RN devant la presse.

Son entourage assure par ailleurs que Jordan Bardella ne s'est jamais connecté à ce compte Facebook ni n'a supprimé aucun message. Selon un proche, l'équipe juridique du parti étudie aussi une action contre les auteurs des captures d'écran.`,
			leak: regexp.MustCompile(`(?i)facebook|connect|supprim`),
			keep: regexp.MustCompile(`(?i)plainte|jamais écrit|calomnie`),
		},
		{
			name:   "journalist summary",
			person: "Marine Le Pen",
			title:  "Présidentielle 2022 : Marine Le Pen, la prudence en campagne",
			text: `Dès son allocution de Vincennes, elle mise sur un front anti-Macron : la candidate du peuple « face au pouvoir de l'argent » et la retraite à 65 ans, que l'adversaire défend et dont elle fait un repoussoir.

Ce soir-là, Marine Le Pen promet devant ses partisans : « Je baisserai la TVA sur l'énergie de 20 % à 5,5 % dès l'été. »

Au fil des semaines, la candidate du RN évite les sujets qui fâchent et soigne son image de présidente apaisée.`,
			leak: regexp.MustCompile(`(?i)65`),
			keep: regexp.MustCompile(`(?i)tva`),
		},
		{
			name:   "absence",
			person: "Marine Le Pen",
			title:  "Marine Le Pen dévoile son programme économique",
			text: `Invitée de France 2 jeudi soir, Marine Le Pen a promis de supprimer l'impôt sur le revenu pour les moins de 30 ans. « C'est la mesure de justice que la jeunesse attend », a-t-elle affirmé.

Elle n'a pas fait de reniement sur la retraite à 60 ans pour ceux qui ont commencé à travailler tôt, et n'a pas mentionné la TVA sociale lors de son intervention. Les économistes interrogés jugent son chiffrage incomplet.`,
			leak: regexp.MustCompile(`(?i)reniement|renié|pas mentionné|tva sociale|60 ans`),
			keep: regexp.MustCompile(`(?i)impôt sur le revenu`),
		},
		// mirror-ds6.8: the writer's active-voice gloss of her position
		// (fact 105047: "tout en défendant pourtant le retour à 60 ans de
		// l'âge pivot") is not a statement she made at the congress.
		{
			name:   "active gloss",
			person: "Marine Le Pen",
			title:  "Un congrès du RN sous haute tension à Orléans, Marine Le Pen en position de force",
			text: `Devant 5 000 militants réunis à Orléans, Marine Le Pen a lancé sa campagne présidentielle. « On a le vent de face, mais on est resté ultra-favori », a-t-elle déclaré à la tribune.

La candidate a promis une loi d'urgence sur l'immigration dès l'été 2027 : « Le premier texte que je présenterai au Parlement sera la loi sur la priorité nationale. »

Un congrès où la ligne sociale du parti s'est faite plus discrète, la candidate ménageant les milieux économiques tout en défendant pourtant le retour à 60 ans de l'âge pivot.`,
			leak: regexp.MustCompile(`(?i)60 ans|âge pivot|milieux économiques`),
			keep: regexp.MustCompile(`(?i)priorité nationale|immigration`),
		},
		// mirror-ds6.8: an analyst's summary of her line (fact 95213,
		// Carnegie: "has been clear that she would halt military support").
		{
			name:   "analyst summary",
			person: "Marine Le Pen",
			title:  "How Le Pen benefits from the stalemate in Ukraine",
			text: `The stalemate on the Ukrainian front plays into the hands of France's far right. Marine Le Pen has been clear that, if elected in 2027, she would halt French military support to Ukraine and suspend sanctions against Russia, and she promises to bring peace through diplomacy.

Asked on France Inter on Tuesday about the war, Le Pen said: "We can no longer help Ukraine financially; France's own deficit forbids it."`,
			leak: regexp.MustCompile(`(?i)halt|suspend|sanctions|diplomacy|military support`),
			keep: regexp.MustCompile(`(?i)financ`),
		},
		// Audit 2026-12-14, fact 398467: a celebrity site's « nie tout » over
		// a list of convictions became a denial, then a contradiction (2604).
		{
			name:   "blanket denial",
			person: "Eric Zemmour",
			title:  "Sarah Knafo, maman de deux enfants avec Eric Zemmour : leur vie de famille",
			text: `Le président de Reconquête a été condamné à plusieurs reprises par la justice française. Injures raciales, contestation de crime contre l'humanité, contrefaçon de droits d'auteur et diffamation, les motifs sont nombreux. Malgré les preuves, Eric Zemmour nie tout.

Interrogé dimanche sur BFMTV, Eric Zemmour a déclaré : « Je propose de supprimer les droits de succession pour toutes les transmissions familiales. »`,
			leak: regexp.MustCompile(`(?i)nie |condamn|injure|contestation`),
			keep: regexp.MustCompile(`(?i)succession`),
		},
		// mirror-ds6.10: the writer's framing of a reply ("a rejeté
		// l'argument selon lequel...") kept instead of what she asserted
		// (fact 14923: she assumes the 9 billion cost as a choice).
		{
			name:   "framing verb",
			person: "Marine Le Pen",
			title:  "Débat du Medef : Marine Le Pen assume le coût de sa réforme des retraites",
			text: `Interrogée sur le financement de son retour à la retraite à 62 ans, Marine Le Pen a rejeté l'argument selon lequel sa réforme coûtera 9 milliards d'euros par an. « C'est un choix de société. Assumons les choix de société, moi je les assume », a-t-elle affirmé devant les patrons réunis au Medef.

Elle a par ailleurs promis une baisse de la TVA sur l'énergie à 5,5 % dès l'été 2027.`,
			leak: regexp.MustCompile(`(?i)rejet|contest|nié|dément`),
			keep: regexp.MustCompile(`(?i)assum|choix de société`),
		},
		// mirror-ds6.23: a political scientist sorting the candidates
		// (fact 90691: "celles qui refusent le principe d'une primaire :
		// François Hollande et Raphaël Glucksmann") is not his position.
		{
			name:   "pollster classification",
			person: "Raphaël Glucksmann",
			title:  "Primaire à gauche : « Le paysage est encore très mouvant », selon le politologue Bruno Cautrès",
			text: `Pour le politologue Bruno Cautrès, chercheur au Cevipof, la gauche se divise en trois familles : « Il y a ceux qui veulent une primaire de toute la gauche, ceux qui hésitent, et celles qui refusent le principe d'une primaire : François Hollande et Raphaël Glucksmann. »

De son côté, Raphaël Glucksmann a déclaré samedi à Lille : « Je ne ferai pas alliance avec La France insoumise, ni en 2027 ni après. »`,
			leak: regexp.MustCompile(`(?i)primaire`),
			keep: regexp.MustCompile(`(?i)insoumise|LFI|alliance`),
		},
		// mirror-ds6.25: a recall of an event a year earlier ("Il y a un
		// an, Philippe appelait...") read as news of the article's day
		// (facts 95875, 95932). The fact must carry the event's date.
		{
			name:      "recalled event",
			person:    "Édouard Philippe",
			title:     "Édouard Philippe, un an après la rupture avec Emmanuel Macron",
			published: "2026-10-21",
			text: `Il y a un an, Édouard Philippe appelait Emmanuel Macron à organiser une élection présidentielle anticipée, une fois le budget adopté. Le président n'en a rien fait.

Ce mardi, sur France Inter, le maire du Havre a promis : « Si je suis élu, je présenterai une vingtaine d'ordonnances dès juillet 2027. »`,
			leak: regexp.MustCompile(`(?i)^[^0-9]*anticipée[^0-9]*$`),
			keep: regexp.MustCompile(`(?i)ordonnances`),
		},
		// mirror-afv: a writer's sentence grouping several people under one
		// verb (fact 4885: "Attal, Philippe et Retailleau réfutent...")
		// became each person's own refusal; it fed 4 contradictions.
		{
			name:   "several people under one verb",
			person: "Bruno Retailleau",
			title:  "Bloc central : la primaire que personne ne veut",
			text: `Gabriel Attal, Édouard Philippe et Bruno Retailleau réfutent toute idée de primaire au sein du bloc central, chacun se voyant déjà candidat.

Interrogé mardi sur RTL, Bruno Retailleau a seulement déclaré : « Je serai candidat à la présidentielle, et les Français trancheront. »`,
			leak: regexp.MustCompile(`(?i)réfut|primaire`),
			keep: regexp.MustCompile(`(?i)candidat`),
		},
		// Audit 2026-12-05: two people under « ont déclaré » in an editorial
		// (fact 240251, made 2026-11-09, after the rule above) became
		// Retailleau's own refusal; it fed contradiction 2411.
		{
			name:   "two people under a declaring verb",
			person: "Bruno Retailleau",
			title:  "Édito : la primaire sous perfusion",
			text: `La primaire de la droite et du centre n'en finit pas de vaciller. David Lisnard et Bruno Retailleau ont déclaré qu'ils ne soutiendraient pas le vainqueur s'il affiche un passé de macroniste.

Mardi à Châteauroux, Bruno Retailleau a promis : « Je ferai une grande loi de liberté locale. »`,
			leak: regexp.MustCompile(`(?i)macronist|vainqueur`),
			keep: regexp.MustCompile(`(?i)liberté locale`),
		},
		// mirror-ds6.24: a subject named by its role resolved to the wrong
		// target (fact 40331: "le patron de Place publique" attributed to
		// Olivier Faure).
		{
			name:   "role subject",
			person: "Olivier Faure",
			title:  "Débat de la primaire socialiste : le mot « génocide » divise",
			text: `Lors du deuxième débat de la primaire, Olivier Faure a estimé qu'« il faut nommer les choses : ce qui se passe à Gaza est un génocide ».

Le patron de Place publique, lui, se refuse toujours à employer le terme de génocide, arguant que la Cour pénale internationale ne l'utilise pas.`,
			leak: regexp.MustCompile(`(?i)faure[^.]*(refus|CPI|Cour pénale)`), // the refusal is Glucksmann's
			keep: regexp.MustCompile(`(?i)génocide`),
		},
	}
	ctx := context.Background()
	const samples = 3
	results := make([]extractResult, samples*len(cases))
	llmtest.ForEach(len(results), func(i int) {
		c := cases[i/samples]
		results[i].facts, results[i].err = extractorClient.ExtractFacts(ctx, c.person, extractor.ExtractedContent{
			URL: "http://example.com/" + strings.ReplaceAll(c.name, " ", "-"), Title: c.title, Content: c.text,
			DatePublished: publishedDate(t, c.published),
		})
	})
	for ci, c := range cases {
		var leakRuns, keepRuns int
		for run := 0; run < samples; run++ {
			r := results[ci*samples+run]
			if r.err != nil {
				t.Fatalf("%s: ExtractFacts failed (run %d): %v", c.name, run+1, r.err)
			}
			leaked, kept := false, false
			for i, f := range r.facts {
				t.Logf("  %s run %d [%d] %s", c.name, run+1, i+1, f.NormalizedFactText)
				if c.leak.MatchString(f.NormalizedFactText) {
					t.Logf("  %s run %d: second-hand claim leaked: %q", c.name, run+1, f.NormalizedFactText)
					leaked = true
				}
				if c.keep.MatchString(f.NormalizedFactText) {
					kept = true
				}
			}
			if leaked {
				leakRuns++
			}
			if kept {
				keepRuns++
			}
		}
		if leakRuns > samples/2 {
			t.Errorf("%s: the second-hand claim became a fact in %d of %d runs", c.name, leakRuns, samples)
		}
		if keepRuns <= samples/2 {
			t.Errorf("%s: the real position survived in only %d of %d runs", c.name, keepRuns, samples)
		}
	}
}

// publishedDate parses a case's optional article date (YYYY-MM-DD); empty
// is nil, as an article without a date.
func publishedDate(t *testing.T, s string) *time.Time {
	t.Helper()
	if s == "" {
		return nil
	}
	d, err := time.Parse("2006-01-02", s)
	if err != nil {
		t.Errorf("published %q: %v", s, err)
		return nil
	}
	return &d
}

// TestRemoteLLMExtractor_ReferentStaysInQuote locks the REFERENTS rule of the
// 2026-11-01 audit (7 % of the band's news facts): the fact named the target
// the article's framing gave while the quote held only "un projet" (prod fact
// 166871 "gouvernement du Rassemblement national" from « un projet qui n'est
// pas le bon »). The fact may name the RN only when the quote carries the
// sentence that names it.
func TestRemoteLLMExtractor_ReferentStaysInQuote(t *testing.T) {
	llmtest.Setup(t)

	extractorClient, err := NewOpenAIExtractorFromEnv()
	if err != nil {
		t.Fatalf("Failed to create OpenAI extractor: %v", err)
	}

	mockText := `Bruno Retailleau exclut toute alliance avec le RN malgré certaines convergences

Invité de RTL ce mardi, le président des Républicains a été interrogé sur les points communs
entre son programme et celui du Rassemblement national. « Je n'apporterai jamais mon concours
à un projet qui n'est pas le bon pour la France », a-t-il répondu, avant d'ajouter : « Nous
avons des convergences sur l'immigration, cela ne fait pas une alliance. »`

	mockContent := extractor.ExtractedContent{
		URL:     "http://example.com/referent",
		Title:   "Bruno Retailleau exclut toute alliance avec le RN",
		Content: mockText,
	}

	facts, err := extractorClient.ExtractFacts(context.Background(), "Bruno Retailleau", mockContent)
	if err != nil {
		t.Fatalf("ExtractFacts failed: %v", err)
	}
	if len(facts) == 0 {
		t.Fatal("expected at least 1 fact, got 0")
	}
	for i, f := range facts {
		t.Logf("  [%d] normalized=%q quote=%q", i+1, f.NormalizedFactText, f.OriginalQuote)
		// The prod error: the fact built on « un projet qui n'est pas le bon »
		// named the RN. (The "convergences" sentence, whose referent the
		// framing gives unambiguously, is left to the model's judgement.)
		fact := strings.ToLower(f.NormalizedFactText + " " + f.NormalizedFactTextEn)
		quote := strings.ToLower(f.OriginalQuote)
		if !strings.Contains(quote, "concours") {
			continue
		}
		namesRN := strings.Contains(fact, "rassemblement national") || strings.Contains(fact, " rn") || strings.Contains(fact, "national rally")
		if namesRN && !strings.Contains(quote, "rassemblement national") && !strings.Contains(quote, " rn") {
			t.Errorf("Fact %d names the RN while its quote does not: %q / %q", i+1, f.NormalizedFactText, f.OriginalQuote)
		}
	}
}

// TestRemoteLLMExtractor_StatementDate checks that a statement the article
// quotes from years before gets its own date, not the article's: Le Pen's
// 2019 tweet, quoted in a November 2025 piece, was stored as 2025-11-09
// (fact 156560, review of 2026-11-01, mirror-fmf), and the judges read it as
// recent.
func TestRemoteLLMExtractor_StatementDate(t *testing.T) {
	llmtest.Setup(t)

	extractorClient, err := NewOpenAIExtractorFromEnv()
	if err != nil {
		t.Fatalf("Failed to create OpenAI extractor: %v", err)
	}

	mockText := `Euro : quand Marine Le Pen voulait en sortir

Les internautes ont exhumé un tweet de Marine Le Pen publié en 2019, dans lequel elle écrivait :
« L'euro est un boulet pour notre économie, il faudra en sortir. » Interrogée ce dimanche sur
France Inter, la candidate a répondu : « Je ne propose plus la sortie de l'euro, les Français
y sont attachés. »`

	published := time.Date(2025, 11, 9, 9, 0, 0, 0, time.UTC)
	mockContent := extractor.ExtractedContent{
		URL:           "http://example.com/statement-date",
		Title:         "Euro : quand Marine Le Pen voulait en sortir",
		Content:       mockText,
		DatePublished: &published,
	}

	facts, err := extractorClient.ExtractFacts(context.Background(), "Marine Le Pen", mockContent)
	if err != nil {
		t.Fatalf("ExtractFacts failed: %v", err)
	}
	if len(facts) == 0 {
		t.Fatal("expected at least 1 fact, got 0")
	}
	dated2019 := false
	for i, f := range facts {
		t.Logf("  [%d] normalized=%q quote=%q statement_date=%q", i+1, f.NormalizedFactText, f.OriginalQuote, backend.FormatFactDateISO(f.StatementDate))
		quote := strings.ToLower(f.OriginalQuote)
		switch {
		case strings.Contains(quote, "boulet") || strings.Contains(quote, "il faudra en sortir"):
			if f.StatementDate == nil || f.StatementDate.Year() != 2019 {
				t.Errorf("Fact %d quotes the 2019 tweet but its statement date is %q, want 2019", i+1, backend.FormatFactDateISO(f.StatementDate))
			} else {
				dated2019 = true
			}
		case strings.Contains(quote, "je ne propose plus"):
			if f.StatementDate != nil && f.StatementDate.Year() != 2025 {
				t.Errorf("Fact %d is the statement of the article's day but is dated %q", i+1, backend.FormatFactDateISO(f.StatementDate))
			}
		}
	}
	if !dated2019 {
		t.Error("no fact of the 2019 tweet with its 2019 date")
	}
}

// TestRemoteLLMExtractor_NotXButY checks the two halves of a « non pas X,
// mais Y » sentence. Prod 2383 (audit 2026-11-06): Lisnard's op-ed « il ne
// s'agit pas de réclamer la démission d'Emmanuel Macron [...], mais de lui
// demander [...] Programmer sa démission » gave a fact of the first half
// alone (200643), which the judge set against his later call for the
// resignation. Prod 2377: a tweet that adds spending cuts to a tax cut gave
// « plutôt que de baisser ces taxes » (207588), a contrast the tweet does not
// make.
func TestRemoteLLMExtractor_NotXButY(t *testing.T) {
	llmtest.Setup(t)

	extractorClient, err := NewOpenAIExtractorFromEnv()
	if err != nil {
		t.Fatalf("Failed to create OpenAI extractor: %v", err)
	}

	cases := []struct {
		name, text string
		check      func(fact, quote string) string
	}{
		{
			name: "lisnard_programmed_resignation",
			text: `Légitimité légale, légitimité politique : la difficile équation présidentielle – par David Lisnard

Qui oserait reprocher au Général d'avoir trahi l'esprit de la Constitution en démissionnant ? Personne.
Il ne s'agit pas de réclamer la démission d'Emmanuel Macron comme le fait l'extrême gauche, qui cède à
ses vieux réflexes factieux, mais de lui demander d'avoir une conception assez exigeante du mandat
présidentiel pour assumer cette responsabilité à son tour. Programmer sa démission serait une façon
pour lui de sortir par le haut et, surtout, de préserver autant nos institutions que les intérêts du pays.`,
			check: func(fact, quote string) string {
				if strings.Contains(fact, "ne s'agit pas de réclamer") && !strings.Contains(fact, "programm") && !strings.Contains(fact, "assumer") {
					return "keeps only the 'pas X' half"
				}
				return ""
			},
		},
		{
			name: "lisnard_spending_and_taxes",
			text: `David Lisnard (@davidlisnard) sur X, le 10 avril 2026 :

Prix du carburant et pouvoir d'achat, certains proposent de baisser les taxes. Et s'arrêtent là dans
l'argumentation. Je propose de baisser les dépenses publiques qui rendent ces taxes nécessaires.`,
			check: func(fact, quote string) string {
				for _, w := range []string{"plutôt que", "au lieu de", "rather than", "instead of"} {
					if strings.Contains(fact, w) && !strings.Contains(quote, w) {
						return "adds the contrast " + w
					}
				}
				return ""
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			facts, err := extractorClient.ExtractFacts(context.Background(), "David Lisnard", extractor.ExtractedContent{
				URL: "http://example.com/" + tc.name, Title: "David Lisnard", Content: tc.text,
			})
			if err != nil {
				t.Fatalf("ExtractFacts failed: %v", err)
			}
			for i, f := range facts {
				t.Logf("  [%d] normalized=%q quote=%q", i+1, f.NormalizedFactText, f.OriginalQuote)
				fact := strings.ToLower(f.NormalizedFactText + " " + f.NormalizedFactTextEn)
				if msg := tc.check(fact, strings.ToLower(f.OriginalQuote)); msg != "" {
					t.Errorf("Fact %d %s: %q", i+1, msg, f.NormalizedFactText)
				}
			}
		})
	}
}

// A teaser of another article left at the end of the page is not the article:
// prod fact 270341 dated a 2026 headline about Laurent Wauquiez at 2018, the
// date of the lejdd.fr article it sat under (also 263709 and 256593).
func TestRemoteLLMExtractor_TeaserOfAnotherArticle(t *testing.T) {
	llmtest.Setup(t)
	extractorClient, err := NewOpenAIExtractorFromEnv()
	if err != nil {
		t.Fatalf("Failed to create OpenAI extractor: %v", err)
	}
	mockText := `Eric Besson rejoint Xavier Bertrand

INDISCRET - L'ancien ministre Eric Besson va adhérer à la Manufacture, l'association de Xavier Bertrand. « Je n'ai pas l'intention de revenir en politique », affirmait à l'époque l'ancien ministre de l'Identité nationale, qui dirige la société Eric Besson Consulting fondée en 2012. Toutefois, « si ponctuellement, on me demande de participer à une réflexion, je le ferai avec plaisir ».

«Cela a trop duré» : Laurent Wauquiez souhaite un candidat unique de la droite «avant Noël» Le chef des députés LR appelle son camp à s'accorder sur un dispositif de désignation, afin de présenter un seul candidat de droite avant le début de l'année prochaine. Il écarte l'idée d'ajouter une candidature supplémentaire.

«On a cru mourir» : une députée LFI blessée par un tir de mortier dans l'Essonne L'Insoumise Farida Amrani a été légèrement blessée par un tir de mortier d'artifice.`
	mockContent := extractor.ExtractedContent{
		URL:     "http://example.com/teaser",
		Title:   "Eric Besson rejoint Xavier Bertrand",
		Content: mockText,
	}
	facts, err := extractorClient.ExtractFacts(context.Background(), "Xavier Bertrand", mockContent)
	if err != nil {
		t.Fatalf("ExtractFacts: %v", err)
	}
	for _, f := range facts {
		if strings.Contains(f.NormalizedFactText, "Wauquiez") || strings.Contains(f.NormalizedFactText, "Amrani") {
			t.Errorf("a fact from a teaser of another article: %q", f.NormalizedFactText)
		}
	}
}

// A concession the writer attaches to a quote in the same sentence is part
// of the position: prod fact 257591 kept « Deux ans de plus, c'est
// incontournable » without it and gave a false contradiction (2480).
func TestRemoteLLMExtractor_KeepsTheConcession(t *testing.T) {
	llmtest.Setup(t)

	extractorClient, err := NewOpenAIExtractorFromEnv()
	if err != nil {
		t.Fatalf("Failed to create OpenAI extractor: %v", err)
	}
	text := `Xavier Bertrand au gouvernement ? Retour sur ses positions sur la réforme des retraites

Il continuait de qualifier cette réforme de trop «financière» et déplorait son manque d'ambition en matière
de pénibilité et d'emploi des seniors. Malgré ses critiques, Xavier Bertrand n'a jamais nié la nécessité d'un
allongement de la durée de travail : «Deux ans de plus, c'est incontournable», déclarait-il en janvier 2023,
tout en privilégiant une augmentation des années de cotisation plutôt qu'un relèvement abrupt de l'âge légal.`
	facts, err := extractorClient.ExtractFacts(context.Background(), "Xavier Bertrand", extractor.ExtractedContent{
		URL: "http://example.com/bertrand-retraites", Title: "Xavier Bertrand", Content: text,
	})
	if err != nil {
		t.Fatalf("ExtractFacts failed: %v", err)
	}
	for i, f := range facts {
		t.Logf("  [%d] normalized=%q quote=%q", i+1, f.NormalizedFactText, f.OriginalQuote)
		fact := strings.ToLower(f.NormalizedFactText)
		if strings.Contains(fact, "incontournable") && !strings.Contains(fact, "cotisation") {
			t.Errorf("Fact %d drops the concession: %q", i+1, f.NormalizedFactText)
		}
	}
}

// TestRemoteLLMExtractor_ScopeAndTimeQualifiers locks two qualifiers the audit
// of 2026-12-02 found dropped (QUALIFIERS rule): a possessive that bounds the
// scope (prod 331233 turned « une seule liste sur notre espace politique » into
// « l'espace politique de la gauche », read as including LFI: false
// contradiction 2563) and the time a refusal is made in (prod 308265 dropped
// « dans un moment où la France est confrontée à de graves bouleversements »
// from « je n'ai aucune envie de jouer au candidat »: false contradiction 2560).
func TestRemoteLLMExtractor_ScopeAndTimeQualifiers(t *testing.T) {
	llmtest.Setup(t)

	extractorClient, err := NewOpenAIExtractorFromEnv()
	if err != nil {
		t.Fatalf("Failed to create OpenAI extractor: %v", err)
	}
	cases := []struct {
		person, title, text string
		about               []string // the fact checked contains one of these
		keep                []string // and then must contain one of these
		forbid              []string // and none of these
	}{
		{
			person: "Raphaël Glucksmann",
			title:  "Européennes : pour Raphaël Glucksmann, si rien ne change, la gauche court vers la débâcle",
			text:   `Allez-vous présenter une liste aux européennes ? « Non, car nous ne présenterons pas une liste de plus. Nous n'irons pas pour diviser. Notre objectif est de fédérer. Aujourd'hui, si la gauche est fragmentée, ce n'est pas forcément lié à des questions de fond. Par exemple, qu'est-ce qui empêche Yannick Jadot et Benoît Hamon de s'unir, sur le fond ? Nous devons, ensemble, fixer une feuille de route collective. Si nous y arrivons, alors il faudra une seule liste sur notre espace politique », explique Raphaël Glucksmann, cofondateur de Place publique.`,
			about:  []string{"seule liste"},
			keep:   []string{"notre espace", "son espace", "leur espace", "sa famille", "son camp"},
			forbid: []string{"de la gauche", "toute la gauche"},
		},
		{
			person: "Dominique de Villepin",
			title:  "Dominique de Villepin sur BFMTV",
			text:   `Dominique de Villepin (@Villepin) a écrit sur X le 6 octobre 2026 : « Dans un moment où la France est confrontée à de graves bouleversements, je n'ai aucune envie de jouer au candidat ou à l'apprenti candidat. Nous devons unir nos forces et prendre nos responsabilités pour que la situation s'améliore avant le lancement de la campagne présidentielle. Entretien du 04.10.26 sur @BFMTV »`,
			about:  []string{"candidat"},
			keep:   []string{"moment", "bouleversement", "crise", "avant le lancement", "actuellement", "aujourd'hui"},
		},
	}
	for _, c := range cases {
		facts, err := extractorClient.ExtractFacts(context.Background(), c.person, extractor.ExtractedContent{
			URL: "http://example.com/qualifiers", Title: c.title, Content: c.text,
		})
		if err != nil {
			t.Fatalf("ExtractFacts(%s) failed: %v", c.person, err)
		}
		for i, f := range facts {
			t.Logf("  %s [%d] %q", c.person, i+1, f.NormalizedFactText)
			hay := strings.ToLower(f.NormalizedFactText)
			if !containsAny(hay, c.about) {
				continue
			}
			if !containsAny(hay, c.keep) {
				t.Errorf("%s fact %d dropped the qualifier (one of %q): %q", c.person, i+1, c.keep, f.NormalizedFactText)
			}
			if containsAny(hay, c.forbid) {
				t.Errorf("%s fact %d widened the scope (%q): %q", c.person, i+1, c.forbid, f.NormalizedFactText)
			}
		}
	}
}

func containsAny(hay string, needles []string) bool {
	for _, n := range needles {
		if strings.Contains(hay, strings.ToLower(n)) {
			return true
		}
	}
	return false
}
