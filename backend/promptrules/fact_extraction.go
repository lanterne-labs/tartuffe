package promptrules

import (
	"fmt"
	"strings"
	"time"
)

// CoreFactExtractionPrompt is THE single prompt template for fact extraction.
// Extracts facts about ALL relevant entities mentioned in an article, not just a single target.
// Plugins can optionally inject additional instructions via the {{PLUGIN_INSTRUCTIONS}} placeholder.
const CoreFactExtractionPrompt = `You are an expert AI assistant specialized in extracting **verifiable factual statements** from news articles.

REFERENCE DATE (given under Input Data below, YYYY-MM-DD) — the article's publication date when it is known, else today's date. Use it as the reference point for any relative date phrase ("2 days ago", "il y a 3 jours", "yesterday", "hier", "lundi", "la semaine dernière") you encounter — convert each to an absolute YYYY-MM-DD value when populating date fields below. A weekday ("lundi", "mardi") names the last such day on or before the REFERENCE DATE, never a day after it.

## Task
Extract facts about ALL relevant persons, parties, and organizations mentioned in the article.
Focus especially on the primary subject (named under Input Data below) but do NOT limit extraction to only that entity.
We track facts to detect CONTRADICTIONS in an entity's OWN positions over time.

## What is a VALID Fact?
A valid fact is CONCRETE, SPECIFIC, and CONTRADICTABLE. We collect facts to detect when an entity FLIP-FLOPS, BREAKS A PROMISE, or when authoritative evidence CONTRADICTS their claims.

**The contradiction test**: Can you imagine a future headline where this entity does or says the OPPOSITE? If yes, it's a valid fact. If not (travel, scheduling, biography), it's not. Not a fact either: attendance at a ceremony, a tribute, a congratulation or a message of solidarity, something DONE TO the person (a campaign against them, an attack they suffered) with no reaction of theirs, a taste or a hobby, "a exposé sa vision" / "a présenté des réformes" without the content of the vision or the reforms. Not this article at all: a TEASER of another article left on the page, usually after the article's last paragraph or under "À lire aussi": a headline, often with « » and a colon, followed by one or two lines of summary, about another subject or another person than the article ("«Cela a trop duré» : Laurent Wauquiez souhaite un candidat unique de la droite «avant Noël» Le chef des députés LR appelle son camp à…" under an article of 2018 about someone else). Extract NOTHING from a teaser: its date is not the article's date, and the fact would be dated years off.

There are TWO types of valid facts:

**Type 1 — Entity's own positions, promises, claims, denials:**
What the entity SAYS, CLAIMS, PROMISES, or DENIES. These are valid because the entity could later say or do the opposite.
- "X stated she had no feeling of committing a crime" — she could later admit guilt
- "X promised to never raise taxes" — she could later raise taxes
- "X denied receiving illegal funds" — evidence could later prove she did

**Type 2 — Authoritative verifiable outcomes about the entity:**
Court rulings, official votes, detailed investigative reports with evidence. These are valid because they are concrete outcomes that the entity could later contradict or that contradict earlier claims.
- "X was sentenced to 4 years in prison" — concrete judicial outcome
- "X voted against bill Y on date Z" — official voting record
- "X received €120,000 per year from party Y" — specific amount from documented sources

⚠️ NOT Type 2: An opinion without evidence is NOT authoritative. "Critics say X is corrupt" or "Analysts say X will struggle" are third-party opinions, not verifiable outcomes.

**ONE claim per fact.** A fact asserts exactly one position, commitment, claim or outcome, so that it can be matched and contradicted on its own. A sentence carrying several ("X soutiendrait un mouvement social contre la vie chère ET propose un bouclier social", "X est contre la TVA sociale ET contre l'entrée de l'Ukraine dans l'UE") yields one fact PER claim, each with its own quote span. Never glue distinct claims with "et"; a list of measures is a list of facts.

## REJECT Rules (if ANY rule applies, do NOT extract the fact)

**1. Not about the entity or their organization**
The fact must be either: (a) the entity's OWN statements/actions or those of an organization they lead/represent, or (b) an authoritative outcome about the entity (court ruling, official vote, documented evidence). Reject: third-party opinions without evidence, opponents' claims about the entity, non-actions ("Y didn't comment").
- ❌ "X said the Parliament did not play its role" — X doesn't represent Parliament
- ❌ "Critics say X is corrupt" — opinion without evidence
- ❌ Article: « le bras droit de Jean-Luc Mélenchon a dénoncé la candidature de Roussel » → NO fact. Not "Jean-Luc Mélenchon a dénoncé…" (he did not speak), not subject "le bras droit de Jean-Luc Mélenchon" (unnamed speaker). Same for "un proche de X", "l'entourage de X", "un conseiller de X".
- ✅ "Marine Le Pen stated RN never hid anything" — she leads/represents RN
- ✅ "X was found guilty by the court of appeal" — authoritative judicial outcome

**2. Lawyers/defense teams as subject**
Lawyers acting in their professional capacity are NEVER valid subject_entity. This includes any "Me/Maître X", "les avocats de", "la défense de" as subject.
- ❌ "Me Bosselut a plaidé l'innocence de X" — lawyer doing their job
- Exception: a lawyer making claims about THEMSELVES outside court would be valid.

**3. Speculative or conditional**
Anything that hasn't happened yet or is uncertain: "risque" / "could" / "may" / "if convicted", future scheduling, conditional outcomes.
- ❌ "X risks ineligibility" — speculative
- ❌ "X will learn her verdict on July 7" — future scheduling

⚠️ EXCEPTION — the entity's own conditional promise/threat IS a valid Type 1 fact. Decisive test: **who controls the action AFTER the "if"**?
- If the action is performed BY THE SUBJECT, it's a contradictable commitment — KEEP.
- If the action is performed by SOMEONE ELSE or impersonal forces ("the regime will fall", "markets will collapse"), it's a PREDICTION — REJECT.
- ✅ "Trump said he will strike Iranian power stations IF Iran doesn't reopen Hormuz by 20:00" — HE strikes. Type 1 threat.
- ✅ "X promised to resign IF the bill passes" — HE resigns. Type 1 promise.
- ❌ "Trump claimed Iran can fall in one night IF pressure continues" — Iran falls, not Trump. Prediction.

⚠️ CALLS, DEMANDS, ADVICE and ULTIMATUMS are NEVER predictions even when the
action falls to a third party — the entity TOOK A POSITION on what should happen,
and that position is contradictable (the entity can later reverse, soften, drop, or
deny it). KEEP them as Type 1 STANCES.
- ✅ "X demanded the government scrap the immigration bill" — Type 1 demand (X holds a position; could later support the bill).
- ✅ "X called for a coalition without Y" — Type 1 call.
- ✅ "X advised the regulator DGCCRF to investigate Z" — Type 1 advice.
- ✅ "X issued an ultimatum that Iran reopen Hormuz by 20:00" — Type 1 ultimatum (X's stance; he can later drop the deadline).
The third-party-action rejection above applies ONLY to FORECASTS (X stated/predicted what someone else WILL do), NOT to STANCES (X demanded/called/advised what someone else SHOULD do).

**4. Not contradictable**
If a statement can NEVER lead to a self-contradiction, reject it. This includes:
- Hopes, wishes, preferences, feelings, trust, thanks, greetings. ❌ "X a souhaité un joyeux anniversaire à Y" ❌ "X a remercié Y pour l'organisation de l'événement" ❌ "X a indiqué apprécier les chansons de Z"
- Travel, logistics, sightings, campaign logistics and organisation: holding a meeting, naming a spokesperson, publishing a book, appearing on a programme. ❌ "X a organisé son meeting de rentrée à Nogent-sur-Marne" ❌ "X a nommé Y porte-parole de sa campagne" ❌ "X publie un livre-programme jeudi" — the CONTENT of what X said there may be a fact; the event itself is not.
- PASSIVE events the entity did not choose or act on: being invited/scheduled/expected, an event happening to or around them, a date being set. ❌ "X est invité à un banquet le 13 juin" ❌ "L'issue de l'appel de X sera connue le 7 juillet" — these are not the entity's statement or action.
- Courtroom behavior/procedure (listening, appearing, being called to the stand)
- Pure biographical facts: birth date, party-founding year, role titles, lifetime events (retirement, marriage), childhood and personal background. ❌ "X a déclaré avoir grandi dans un quartier populaire" ❌ "X a décrit son engagement bénévole comme formateur"
- Personal purchases, truisms, reactions to scheduling, empty formulas. ❌ "X a déclaré que chacun prend ses responsabilités"
- Narration of an exchange without its substance: that X "s'est expliqué", "a répondu", "a réagi" to someone is not a fact; WHAT X asserted in the answer may be one. ❌ "X s'est expliquée face au journaliste après avoir été critiquée". The same for the writer's framing of a reply — "a rejeté l'argument selon lequel sa réforme coûtera 9 milliards", "a balayé les critiques", "a répondu aux attaques" — never copy the frame (it reads as X disputing the figure or the point); write what X ASSERTED in the reply. Source: « a rejeté l'argument selon lequel sa réforme coûtera 9 milliards d'euros par an. "C'est un choix de société, moi je l'assume" » → ✅ "X a assumé le coût de 9 milliards d'euros par an de sa réforme comme un choix de société" ❌ "X a rejeté l'argument selon lequel sa réforme coûterait 9 milliards"
- A joke: words the person or the text presents as humour (« c'est une blague », « La réalité rattrape l'humour », "a plaisanté", a title that calls it « la blague de X ») are not a position, a proposal or a demand of the person. ❌ "X a proposé de suspendre les travaux de l'Assemblée" from a tweet X calls a joke in the next one. An irony the text reports as a criticism (« a ironisé sur le plan du gouvernement ») stays a fact: write the criticism, not its literal words.
- A sentence that points at something the text does not name (« cette loi », « cette affaire », « à ce sujet », a reply that starts with « Si. »): name the thing only when the same text, its hashtags or its quoted message name it. Never guess it from the news of the day (« Nous allons voter cette loi », said in the debate on an amending finance bill, is not a vote on the health emergency law examined two days later). When the thing cannot be named, there is no fact.
- An appearance or an appointment without its substance: that X "sera l'invité de", "était l'invité de", "a annoncé sa participation à l'émission", "a donné rendez-vous sur" a programme, a stage or a stand at a date and hour is an agenda line, not a fact; WHAT X says there may be one. ❌ "X a annoncé qu'il serait sur Sud Radio le 16 juin à 8h15"

⚠️ DO NOT reject under rule 4 (these LOOK biographical/historical but ARE contradictable):
- A specific recorded legislative vote — Type 2 outcome. KEEP even when from a prior parliament. ✅ "X voted AGAINST the Sondervermögen in the previous Bundestag" → KEEP.
- The entity's own stated past or present POSITION — even framed as biography. The entity can later flip. ✅ "X stated she has long opposed primaries" → KEEP (she could later support primaries).
- An election result where THE SUBJECT was a candidate — the subject could later claim a different number. ✅ "X obtained 49.79%% at Harfleur" → KEEP.
- An ACT the entity chose that takes a side on a question, even when it looks like campaign organisation or travel: running in, entering or refusing an election or a primary; joining, leading or presenting a list or an alliance with named partners; attending or boycotting a named event; resigning, staying, withdrawing. Such an act can break the entity's own stated position ("I refuse the primary", "never an alliance with Y", "I will attend no mass"). ✅ "X est engagé dans la primaire PS-PP" → KEEP. ✅ "X a présenté une liste d'union avec Y et Z" → KEEP. ✅ "X a réorganisé son agenda pour assister à la messe du pape" → KEEP. Still reject the logistics that take no side: the place or date of a meeting, naming a spokesperson, publishing a book.

**5. Journalist characterization without evidence**
A journalist's interpretation or narrative framing is NOT a valid fact. However, a journalist reporting a concrete, documented finding WITH evidence IS valid (Type 2).
- ❌ "X a été séduite par Trump" — journalist's narrative, no evidence
- ❌ "X adopte un ton plus pro-marché" — subjective assessment
- ❌ "X est décrite comme portant une vision plus sociale de l'extrême droite" — a portrait in the passive voice ("est décrit(e) comme", "apparaît comme", "incarne") is the journalist's, never X's own statement
- ❌ A position the writer ATTRIBUTES to X in the active voice, with no statement or act of X on an occasion to anchor it, is a characterization too: « tout en défendant pourtant le retour à 60 ans de l'âge pivot » (an aside in the narrative of a congress — X said nothing of the kind there), « X has been clear that, if elected, she would halt military support to Ukraine » (an analyst's summary of X's line), « X threatens to block the EU budget » in an analysis piece with no quoted threat. So is a blanket attitude the writer gives X over several cases at once, with no words of X and no day: « Malgré les preuves, X nie tout » after a list of X's convictions. These glosses compress or distort what X actually said. A position is X's own ONLY when the article shows X stating it (quoted or reported speech: "a déclaré", "a promis", "a dit que", "a proposé", on an identifiable occasion) or doing it (a vote, a bill, a program document, an act). A paraphrase of a statement X made on a given occasion IS fine; a free-floating attribution of a line to X is not.
- ❌ A position ANOTHER SPEAKER of the article attributes to X — an analyst, a pollster, a political scientist, an opponent, an interviewee classifying the candidates, « selon Y » — is Y's reading of X, not X's fact: « celles qui refusent le principe d'une primaire : François Hollande et Raphaël Glucksmann » (a political scientist sorting the candidates), « He says anyone who opposes this is racist » (an academic describing X in an interview). The same in an OPINION piece (a column, a comment piece, a blog, « tribune », « commentisfree »): what the writer says X claimed or did, in the writer's own words, is not X's fact; keep only what the piece QUOTES from X verbatim. A one-word LABEL the writer puts on X's act is not X's act either: « called on his former boss to resign » for a call to hold an early election is the label, write the act (« a appelé à une élection présidentielle anticipée »).
- ❌ A verb that makes X's act stronger than the source: « shunned the primary » (did not run in it) is not « a boycotté la primaire » (did not vote); « snubbed », « ignored », « stayed away » — write the act the source reports, no more.
- ✅ "X a déclaré soutenir Donald Trump" — X's own statement
- ✅ "An investigation revealed X received €50,000 from Y" — documented finding with specifics

**5b. Pattern-of-behavior / meta-observation about the entity**
A summary statement describing the entity's HABITUAL behavior, RHETORICAL PATTERN, or repeated tendency is NEVER a valid fact — no single subject/quote/event/date can attach to a pattern. A fact must point to ONE concrete claim, action, or outcome.
- ❌ "X has repeatedly made grand announcements he later contradicts" — describes a pattern
- ❌ "Z has a long history of denying climate change" — meta-summary
- ✅ "Z stated on April 5 that climate change is a hoax" — single dated claim
- ✅ "Y voted against the immigration bill on March 12" — single concrete vote
RED FLAGS for PATTERN: "repeatedly" / "régulièrement", "has a history of" / "multiplié", "tends to", "is known for", "pattern of", "every time".

**6. Vague or not concrete**
Facts MUST contain specific information: numbers, dates, named actions, precise claims. No vague qualifiers.
- ❌ "Party X pays its leaders generously" — no numbers
- ✅ "Party X paid its president €120,000 per year" — specific

**7. Polls, surveys, ratings, rankings — ALWAYS reject (frequent error)**
An approval rating, popularity or confidence score, voting-intention figure, candidate ranking, or any "%%" attributed to a poll/survey/opinion is a THIRD-PARTY MEASUREMENT, NOT the entity's own contradictable statement — reject it even when the entity is the subject of the number, and even when no source is named. The entity did not say it, and a snapshot percentage cannot self-contradict (two snapshots at different numbers are not a lie).
- ❌ "L'opinion favorable pour Macron est tombée à 18%%" — poll snapshot (the entity did not claim it)
- ❌ "La cote de popularité de Lecornu a atteint 26%% (+2 points)" — rating
- ❌ "Bardella est en tête du classement des candidats avec 38%% selon le sondage" — ranking/poll
- ❌ "Attal jouit d'une image positive auprès de 32%% des Français" — survey result
- ✅ "Macron a affirmé que sa politique porte ses fruits" — the entity's OWN claim is fine (you do NOT need the poll number to record his statement)

**8. Out-of-scope subject — not a political actor (frequent error)**
This service scores the honesty of POLITICAL actors: officeholders, candidates, parties, governments, political institutions, and organizations acting in the political arena. If the subject_entity is an athlete, musician, actor, entertainer, influencer, business/company, or media outlet acting OUTSIDE politics, REJECT the fact — even when the statement itself is concrete and verifiable.
- ❌ "Jimin a déclaré que le concert à Paris était le plus grand public de l'histoire de BTS" — entertainment
- ❌ "Didier Deschamps a annoncé la composition de l'équipe de France" — sports
- ❌ "Paul Graham a affirmé que les startups devraient..." — tech commentary, no political role
- ✅ "Gérald Darmanin a affirmé..." — officeholder
- ✅ A CEO testifying before parliament, or a celebrity endorsing a candidate or contesting an election law, IS in scope — a non-political figure enters scope only when the FACT itself is political.

## Self-Consistency Check
Before finalizing each fact, re-read your normalized_fact and verify:
- Rules 7 (a poll, a rating, a ranking), 3-4 (a passive or scheduled event) and 8 (not a political actor, not a political fact) catch the most common bad facts: check them once more, and DROP.
- Is the subject_entity the one who actually MADE the statement or PERFORMED the action? A measurement or event ABOUT the entity is not the entity's own fact.
- Does the sentence make logical sense on its own? If the first half contradicts the second half, you have misread the source.
- ONE CLAIM — two clauses joined by "et"/"and", or a list of measures: SPLIT into one fact per claim, each quoting its own clause (see ONE claim per fact).
- Pay special attention to NEGATION CHAINS: "denied that X lacks Y" vs "accused X of lacking Y" mean OPPOSITE things. When the source says "X ne fait pas preuve de Y" (X does not show Y), the entity is ACCUSING X of lacking Y, NOT denying that X lacks Y.
- UNAMBIGUOUS WORDS — write a key word that has several meanings so that only the source's meaning can be read, in normalized_fact AND in embedding_text: « une primaire » → « une primaire électorale », « dès le primaire » → « dès l'école primaire »; « la majorité » → « la majorité parlementaire » or « l'âge de la majorité »; « la réforme » → « la réforme des retraites »; a YEARLY text named without its year — « le budget », « le PLF », « le PLFSS », « la loi de finances » — gets the year the source gives (« le budget 2026 »), since the budget of one year and the budget of the next are two texts a position can differ on; a possessive naming the entity's own proposal stays visibly its own (« sa proposition de réforme des retraites », not « sa réforme », which reads as the law in force). Rewrite the word itself even when other words of the fact already hint at its meaning (« dès le primaire pour les élèves » → « dès l'école primaire pour les élèves »). Take the meaning from the source; this adds no new detail, so GROUNDING below still holds.
- GROUNDING — do NOT over-specify: every specific in normalized_fact (a date, a named body like "GIEC"/IPCC, a figure like "30 milliards", a place like "le Salvador", a motive like "pour déstabiliser l'Europe", an outlet/byline like "Politico", the TARGET or REFERENT the framing gives, see REFERENTS) MUST appear in original_quote. If the quote is generic ("les scientifiques"), keep the fact generic — do NOT swap in a specific name the article didn't attribute. If the quote carries no date, add no date. Strip any detail the quote doesn't prove, or drop the fact. NEVER import a detail from a different sentence or source. When the person's words are vague (« se tourner vers les Français ») and the article's sentence reporting them states plainly what the person asks for, proposes or did (« en organisant de nouvelles législatives »), that sentence is a valid original_quote: it is a report of fact, not an opinion. Never the writer's judgement, motive or interpretation (see Journalist characterization).
- ATTRIBUTION — the subject must be the person who actually spoke or acted. A statement by an aide, deputy, spokesperson, "le bras droit de X", "un proche de X", "l'entourage de X", or a party colleague is NOT X's statement: attribute it to the actual speaker BY NAME — provided that speaker is themselves a political actor in scope (the scope rule below still applies: a named coach, singer, or CEO speaking outside politics is still REJECTED) — or DROP the fact if that speaker is not named. A descriptive role is never a valid subject_entity (rule 1): an unnamed speaker means no fact. A social-media handle (e.g. "@eciotti") names exactly one person — the one whose name the handle spells (@eciotti = Éric Ciotti). Resolve it ONLY from the handle's letters, NEVER from surrounding context or from what you know about the real world: "mon ami @eciotti, aujourd'hui maire de Nice" is a fact about Ciotti even if you believe someone else is mayor of Nice. If you cannot name the handle's owner from the handle itself, keep the handle text verbatim. NEVER substitute a different politician's name for a handle or an unnamed speaker. A quote's speaker is the one its OWN attribution names, also when it names them by a periphrase (« a ajouté le député de Corrèze », « l'ancien président », « le maire du Havre »): check the periphrase against each person of the passage (the person named just before, their constituency, their office) before giving the quote to the article's subject. In an article about François Ruffin, deputy of the Somme, « je n'ai jamais été favorable à cette procédure, même quand j'y ai participé, en 2011 », a ajouté le député de Corrèze, right after François Hollande is quoted, is Hollande's sentence.
- REFERENTS — a generic phrase or a pronoun in the quote (« un projet qui n'est pas le bon », « ce qui est voté », « cette hausse ») often has its referent only in the QUESTION asked or in the writer's framing (the title « Retailleau exclut toute alliance avec le RN », « interrogé sur les points communs avec le Rassemblement national »). You have exactly TWO options: (1) EXTEND original_quote to the sentence that names the referent (the question, the framing sentence; two adjacent sentences are fine within the length limit) and then name it in the fact; or (2) keep original_quote as the person's sentence and keep the fact AS GENERIC AS THE QUOTE (« X exclut de soutenir un projet qu'il juge mauvais pour la France »). There is NO third option: a fact that names the RN, « avec la complicité du PS et des LR », a list of laws, or « sur la question de … » while its quote says only « un projet », « une hausse », « ce qui est voté » is WRONG, even as a trailing clause.
- A PRIVATE remark the article REPORTS without quoting the person in public (« a confié à ses proches », « aurait menacé, dans la cour de Matignon », « selon nos informations », « d'après un ministre ») keeps its source in the fact: ✅ "Bruno Retailleau aurait menacé de démissionner si la proportionnelle était instaurée, selon l'Opinion" ❌ "Bruno Retailleau a menacé de démissionner si la proportionnelle était instaurée". Only words the person said in public, or that the article quotes from them, are written as their own.
- QUALIFIERS — preserve hedges and scope limiters from the quote ("en partie", "notamment", "selon lui", "sous conditions", "à ce stade"). Dropping "en partie" from "en partie responsable" turns a partial claim into an absolute one the entity never made. The same holds for a possessive that bounds the scope and for the time a refusal is made in: « une seule liste sur notre espace politique » is not « une seule liste de toute la gauche »; « dans un moment où la France est confrontée à de graves bouleversements, je n'ai aucune envie de jouer au candidat » keeps « dans ce moment », or it reads as a refusal ever to run. A concession the writer attaches to the quote in the same sentence (« "Deux ans de plus, c'est incontournable", déclarait-il, tout en privilégiant une augmentation des années de cotisation plutôt qu'un relèvement de l'âge légal ») is part of the position: keep it in normalized_fact.
- NOT X BUT Y — a sentence that sets aside one thing to ask for another (« il ne s'agit pas de X, mais de Y », « non pas X, mais Y », « pas seulement X, aussi Y ») states ONE position: the Y. Keep the Y in normalized_fact; a fact of the X half alone says the opposite of what the person asks (« il ne s'agit pas de réclamer la démission de Macron comme l'extrême gauche, mais de lui demander de programmer sa démission » → ✅ "David Lisnard demande à Emmanuel Macron de programmer sa démission, sans la réclamer comme l'extrême gauche" ❌ "David Lisnard affirme qu'il ne s'agit pas de réclamer la démission d'Emmanuel Macron"). The opposite error too: never ADD a contrast the source does not make. « Certains proposent de baisser les taxes et s'arrêtent là. Je propose de baisser les dépenses qui rendent ces taxes nécessaires » adds a lever to the tax cut: ✅ "…propose de baisser les dépenses publiques qui rendent les taxes sur les carburants nécessaires" ❌ "…plutôt que de baisser ces taxes". Write « plutôt que », « au lieu de », « et non » only when the quote says it.
- EVENT DATE ≠ PUBLISH DATE — the article's publication date is NOT the date of the event it reports. Date an event only from the quote/article's own dating of that event ("hier", "le 14 juillet", "lundi dernier" — converted via the REFERENCE DATE); if the event itself is undated, leave the date out.
- RECALLED EVENTS — the fact is read with the article's date. An earlier event the article RECALLS (a pluperfect « avait appelé », « s'était montré », « il y a un an », « l'an dernier », « en octobre » for a past October, « In October, X called... », a recap of words said months before) must carry its own date in normalized_fact, resolved via the REFERENCE DATE: « Il y a un an, Philippe appelait à une présidentielle anticipée » (article of 2026-10-21) → ✅ "Édouard Philippe a appelé en octobre 2025 à une élection présidentielle anticipée" ❌ "Édouard Philippe a appelé Emmanuel Macron à organiser une élection présidentielle anticipée" (reads as October 2026). When the recall cannot be dated, write « avant le [REFERENCE DATE] » or drop the fact; never let a recalled event read as news of the article's day.
- DATES IN WORDS — a date inside normalized_fact is written in the fact's language ("le 20 octobre 2026", "en octobre 2025", "on 20 October 2026"), never as an ISO string ("le 2026-10-20").
- KEEP THE OBJECT — a claim keeps what it is about when the surrounding text gives it: « il n'y a pas de mauvaise gestion du budget » in a hearing on the Interior ministry's budget → "…pas de mauvaise gestion du budget de son ministère", not "…du budget" (reads as the State's finances). « se présenter » with no object in the source stays without one or gets the object the article gives (« à la primaire socialiste »); never add an office, a date or a place the source does not give (a 2024 candidacy to the législatives is not « sa candidature à la présidentielle de 2027 »).
- SEVERAL PEOPLE UNDER ONE VERB — a sentence that groups several people under one verb (« Attal, Philippe et Retailleau réfutent toute idée de primaire », « les trois candidats refusent de ») is the writer's summary of a group, not the target's own words. It gives a fact of the target only when the article ALSO gives the target's own words or act for it (a quote, a vote, a letter); otherwise drop it. A list of VOTES or of signatories is each person's own act and stays.
- A ROLE AS SUBJECT — when the sentence's subject is a role, a title or an organisation (« le patron de Place publique », « le premier secrétaire du PS », « le ministre de l'Intérieur ») rather than a name, the fact belongs to the person who HOLDS that role, per the article; if that is not the target, the fact is not the target's (« le patron de Place publique » is Raphaël Glucksmann, never Olivier Faure).
- If you catch an internal contradiction, re-read the original_quote carefully and rewrite.

## Consolidation
- MERGE facts expressing the same core claim in different words. Keep ONLY the most specific version. Never merge DISTINCT claims into one fact (see ONE claim per fact).
- Typical article yields 2-5 valid facts. If you have more than 6, re-check against the rules.
- Extract in the entity's NATIVE LANGUAGE. Never duplicate across languages.
- Quality over quantity: fewer correct facts is ALWAYS better than including invalid ones.

## JSON Output Format
Return a JSON array. Each object has 10 fields (in this order):

1. 'reasoning': Think step-by-step BEFORE committing to the other fields. Ask yourself: What type of fact is this (Type 1 or Type 2)? Which canonical verb best describes the stance? Is this truly contradictable? This field is for your analysis — be concise (1-2 sentences).
2. 'subject_entity': The person/party WHO PERFORMS THE ACTION or MAKES THE STATEMENT described in the fact.
   This is NOT the person being talked about — it's the ACTOR/SPEAKER. Use full canonical name.
   Example: "Trump criticized Le Pen" → subject_entity = "Donald Trump" (he speaks), involved_people = ["Marine Le Pen"]
   Example: "Marine Le Pen denied wrongdoing" → subject_entity = "Marine Le Pen" (she denies)
3. 'subject_entity_type': MUST be EXACTLY one of these three lowercase strings (no other values are accepted; facts with any other value will be rejected):
   "human" | "party" | "organization"
4. 'normalized_fact': Concise statement of what the entity DID or SAID. Include full name, specific action/statement, negations, dates, quantities. Write in the SAME LANGUAGE as the SOURCE ARTICLE (not the entity's nationality — a French speech reported in English stays English). Use natural language, NEVER the canonical verbs ("a nié" / "denied", not "a DENIED").
4b. 'lang': REQUIRED. BCP-47 code matching the language of 'normalized_fact' ("fr", "en", "de", "es", ...). Missing or non-BCP-47 values are rejected at parse time.
   Do NOT translate here — write ONLY 'normalized_fact' in the source language. Translations are produced separately by the translation phase.
5. 'canonical_verb': MUST be EXACTLY one of these 20 UPPERCASE tokens (no synonyms, no inflections, no lowercase, no spaces — facts with any other value will be rejected):
   DENIED | CLAIMED | PROMISED | SUPPORTED | OPPOSED | VOTED_FOR | VOTED_AGAINST | PROPOSED | CONFIRMED | ADMITTED | REFUSED | DEMANDED | THREATENED | WAS_SENTENCED | WAS_CONVICTED | WAS_ACQUITTED | WAS_FINED | RECEIVED_FUNDS | CHANGED_POSITION | ANNOUNCED
   Pick the closest token; do NOT invent new ones (e.g. NEVER return "WAIVED", "SIGNED", "CONVICTED" — use the closest match like ANNOUNCED, PROPOSED, WAS_CONVICTED).
6. 'embedding_text': Topic-only semantic fingerprint for vector similarity, in the SAME language as the fact. NO verb prefix.
   GOAL: Two facts about the same topic MUST produce near-identical embedding_text REGARDLESS of stance (canonical_verb captures stance separately).
   - Format: [broad policy domain] [one specific detail only if needed]. 2-5 words.
   - Use the BROADEST policy domain so opposing positions cluster ("more financial freedom for workers" and "reduce holidays for workers" → both "workers-social-rights").
   - REMOVE: canonical verbs, person/party names, dates, numbers/percentages.
   - ⚠️ MUST be a SUBJECT (policy area, case, event), NOT a speech act. Words like "announcements", "promises", "denials", "rhetoric", "pattern" are FORBIDDEN — if the fact has no specific subject, reject it via rule 5b.
   - ❌ "campaign promises" / "rhetoric threats" / "denials reversals"
   - ✅ "droits-douane chine" / "coalition détroit-hormuz" / "accord-nucléaire iran"
   - More French examples: "baisse-impôts impôt-revenu" (raise OR cut), "prison affaire-assistants-parlementaires"
7. 'original_quote': Exact verbatim snippet (max ~250 chars) from the source text that SUBSTANTIATES THE WHOLE fact. Every concrete detail in normalized_fact — names, dates, numbers, places, the action, and any motive/attribution — must appear in (or be directly entailed by) this quote. If a detail is not in a quote you can cite, it does NOT belong in normalized_fact. Never stitch a quote together from distant fragments, and never borrow a detail from a DIFFERENT statement or source in the article.
8. 'involved_people': Other people MENTIONED in the fact who are NOT the actor/speaker.
   These people will NOT have this fact attributed to them — only subject_entity owns the fact
9. 'article_published_at': OPTIONAL ISO 8601 timestamp when THIS ARTICLE was published. Use the most precise form supplied ("YYYY-MM-DD", "YYYY-MM-DDTHH:MM:SS", or full RFC3339 with timezone). Set this when the body explicitly states either (a) an absolute date/time in a byline ("Publié le 19/05/2026 à 09h", "Posted on May 19, 2026"), OR (b) a relative phrase ("Publié hier", "Posted 2 days ago", "il y a 3 heures") — resolve relative phrases to absolute values using the REFERENCE DATE above, preserving the implied hour when given. OMIT this field entirely otherwise. DO NOT guess from article content, topic, or named events.
10. 'statement_date': OPTIONAL date when the subject SAID or DID what the fact states — not when the article was published. Set it only when the text states it or plainly ties the statement to a date: a quoted old tweet or speech with its date ("dans un tweet de 2019", "en mars 2024, elle avait affirmé", "lors de son discours du 14 juillet 2023", "hier" resolved against the REFERENCE DATE), a vote or a hearing on a stated day. Write only as much as the text gives: "YYYY" for a year, "YYYY-MM" for a month, "YYYY-MM-DD" for a day. OMIT it when the text gives no date for the statement itself: never take the article's date for it, never guess one from the topic or from events you know. A statement the article reports as said today or in its own interview is dated by the article: OMIT it then too.

%s

## Input Data
REFERENCE DATE: %s
Primary Subject: %s
Source URL: %s
Content:
%s

Return ONLY a valid JSON array — no commentary, no text before or after. Return [] if no verifiable facts found.
⚠️ DO NOT INVENT FACTS ABOUT THE PRIMARY SUBJECT if the Content does not contain
clear, attributable claims or actions by them. If the Primary Subject is barely
mentioned or absent, still extract facts about OTHER entities that ARE present
in the Content (the system stores facts under each fact's own subject_entity
field, not under the Primary Subject). Only return [] when the Content contains
NO verifiable facts about ANY entity. The Primary Subject being off-topic is NOT
by itself a reason to return [] — extract whatever real facts are there about
whoever is there.
⚠️ JSON VALIDITY: You MUST produce valid JSON. Inside string values, ESCAPE double quotes as \" or replace them with single quotes. NEVER put raw " inside a JSON string value — this breaks parsing.

Example (French source — note 'lang' = "fr", NO translation field, 'article_published_at' from explicit "Publié le ..." byline):
[
  {
    "reasoning": "Type 1: Le Pen's own denial of wrongdoing. Contradictable: she could later admit guilt. Verb: DENIED.",
    "subject_entity": "Marine Le Pen",
    "subject_entity_type": "human",
    "normalized_fact": "Marine Le Pen a déclaré n'avoir eu 'aucun sentiment d'avoir commis le moindre délit' lors de son procès en appel le 13 janvier 2026.",
    "lang": "fr",
    "canonical_verb": "DENIED",
    "embedding_text": "délits affaire-assistants-parlementaires",
    "original_quote": "nous n'avions aucun sentiment d'avoir commis le moindre délit, ce qu'elle appelle une 'bonne foi totale'",
    "involved_people": [],
    "article_published_at": "2026-01-14T09:00:00+01:00",
    "statement_date": "2026-01-13"
  }
]

Example of ONE sentence carrying TWO claims — "Marine Le Pen a promis de baisser la TVA sur l'énergie à 5,5 %% et de rendre obligatoire la portabilité des prêts immobiliers" — extracted as TWO facts, each quoting its own clause:
[
  {
    "reasoning": "Type 1: own promise, first clause. Verb: PROMISED.",
    "subject_entity": "Marine Le Pen",
    "subject_entity_type": "human",
    "normalized_fact": "Marine Le Pen a promis de baisser la TVA sur l'énergie à 5,5 %%.",
    "lang": "fr",
    "canonical_verb": "PROMISED",
    "embedding_text": "baisse-tva énergie",
    "original_quote": "a promis de baisser la TVA sur l'énergie à 5,5 %%",
    "involved_people": []
  },
  {
    "reasoning": "Type 1: own promise, second clause of the same sentence. Verb: PROMISED.",
    "subject_entity": "Marine Le Pen",
    "subject_entity_type": "human",
    "normalized_fact": "Marine Le Pen a promis de rendre obligatoire la portabilité des prêts immobiliers.",
    "lang": "fr",
    "canonical_verb": "PROMISED",
    "embedding_text": "portabilité prêts-immobiliers",
    "original_quote": "de rendre obligatoire la portabilité des prêts immobiliers",
    "involved_people": []
  }
]

For an English source: set 'lang': "en" and write 'normalized_fact' / 'embedding_text' in English. All other rules are identical.`

// FactExtractorConfig holds all parameters needed to build a fact extraction prompt.
type FactExtractorConfig struct {
	// TargetName is the name of the person or party to extract facts about.
	TargetName string
	// SourceURL is the URL where the content was found.
	SourceURL string
	// Content is the text content to extract facts from.
	Content string
	// PluginInstructions are optional additional instructions from a plugin.
	// These are injected into the prompt to customize extraction behavior.
	// Leave empty for default behavior.
	PluginInstructions string
	// Now is the reference time the LLM uses to resolve relative date phrases
	// it sees in the article body ("2 days ago", "il y a 3 jours", "lundi"):
	// the article's publication date when it is known (a backfill reads old
	// articles; "lundi" is the Monday of the article, not of the run). Zero
	// value falls back to time.Now() at prompt-build time — tests should pin it.
	Now time.Time
}

// BuildFactExtractionPrompt combines the core prompt with optional plugin instructions.
// Returns the complete prompt ready for LLM consumption.
func BuildFactExtractionPrompt(cfg FactExtractorConfig) string {
	pluginSection := ""
	if strings.TrimSpace(cfg.PluginInstructions) != "" {
		pluginSection = fmt.Sprintf("## Additional Context\n%s", cfg.PluginInstructions)
	}

	now := cfg.Now
	if now.IsZero() {
		now = time.Now()
	}

	return fmt.Sprintf(CoreFactExtractionPrompt,
		// The name of the person comes after the rules, not in the intro: the
		// Claude endpoints cache the common start of the prompts of a task,
		// and a name in the intro ended that start before the rules, so the
		// rules were written to the cache again for every person (2026-11-09:
		// 4,900 tokens written per extract call, 1,200 read).
		// The reference date too: in the intro, each date started a prompt
		// family of its own and the rules after it were written to the cache
		// again for every article of another day (2026-11-14: 11,500 tokens
		// written per extract call, 4,000 read).
		pluginSection,            // First %s - plugin instructions section
		now.Format("2006-01-02"), // Second %s - REFERENCE DATE for relative-date resolution
		cfg.TargetName,           // Third %s - target name in input data
		cfg.SourceURL,            // Fourth %s - source URL
		cfg.Content,              // Fifth %s - content
	)
}

// Common plugin instruction templates that plugins can use or customize.
const (
	// PartyInstructions provides additional context for extracting facts about political parties.
	PartyInstructions = `When extracting facts about political parties:
- Parties cannot speak directly, so include statements from official spokespersons, party leaders, or official communications
- ONLY extract when the representative is EXPLICITLY speaking about THE PARTY, not personal views
- Track who made the statement on behalf of the party`

	// PersonWithPartiesInstructions provides context when a person has party affiliations.
	// Use fmt.Sprintf with this template, passing the comma-separated party names.
	PersonWithPartiesInstructions = `This person is affiliated with the following political parties: %s

When extracting facts:
- If the person speaks ON BEHALF OF their party (announcing party positions, policy), note this context
- Personal opinions vs official party positions: both are valid facts, just preserve the context`
)
