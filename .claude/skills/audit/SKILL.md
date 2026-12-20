---
name: audit
description: Full audit of Digital Mirror, the system and its production data, with the fixes. Compares the last days with the days before (the database and the monitoring), reads the errors of every service of the host, checks the outside services the pipeline depends on and the X bot. Reviews the new and debatable contradictions and re-reviews the oldest-reviewed ones, audits random samples of facts, votes, debates, stances and entities from both the latest window and a slice of history walked backwards run after run (so there is always something to audit), turns every judgement gap and data bug found into a prompt rule or code fix with a golden or a test, ships it (goldens on the Batches API, PR, merge, deploy), and prepares the data cleanup for the user's approval. Use it whenever the user types /audit, or asks to review the contradictions, check the latest facts, "make another pass", look for bugs in the data, or check what the worker produced since the last pass.
---

# /audit — review the data, fix what it shows, ship it

The project scores politicians on their contradictions. A wrong contradiction
is an accusation the site makes; a wrong fact or a wrong date is where most of
them come from. Each audit measures where the errors are now, removes the ones
in the data (with the user's approval), and changes the prompts and the code so
the same error does not come back. The fixes are part of every run: a review
without them repeats the same findings the next day.

Read CLAUDE.md first. The rules there hold (bd for issues, goose migrations,
`webfetch` for sites, reasoning before verdict in prompts, `llm.ForEach` for LLM
work, Fish shell quirks).

## Standing rules from the user

- **Authorized without asking**: writing to bd; recording contradiction
  reviews; the host commands (deploys, variable changes) except deletions;
  merging the PR the audit opens.
- **Always ask first**: any deletion of data (facts, contradictions dismissed,
  persons) and any reset. Prepare a script, show the counts, wait for the
  user's yes. Once they say yes, run it yourself.
- Never print a secret. Capture tokens and URLs in shell variables only, and
  filter output with `grep -v 'sk-ant'`. Seat tokens live in
  `CLAUDE_TEAM_PLAN_TOKENS` (named by account); the user's own account is
  never a seat.
- Contradiction definition (revised by the user on 2026-10-31, bd memory
  `contradiction-definition`): real at any gap are the person's words against
  their own ACTS (a vote, a decision, an alliance, a candidacy), a broken
  PROMISE or pledge, a stated-condition walk-back, a DENIAL of their own
  earlier position, a self-exempting double standard, and a claim against a
  court verdict. A change of OPINION alone is real only when the two
  opposite opinions are at most about three months apart and the person
  does not explain it; further apart, or explained, it is an evolution:
  `false`. Anybody may change their mind; the site must not call that a lie.
  `debatable` only when the facts truly leave it open. The rules the judges
  apply are in `backend/promptrules/{false_positives.txt,verify.go,contradiction.go}`.
- Debatable rows (decided with the user on 2026-11-01): a short reversal of a
  few weeks whose second statement is not plainly the opposite, and a
  self-exempting double standard, are KEPT; a pledge downgraded or replaced
  with no act, a general value against a specific measure, a prediction about
  someone else, a gap of many years, an explained learning, a doubtful fact
  and a likely vote error are DISMISSED. The site stays silent when unsure.
- The candidates (`dm persons candidate list`, bd memory `candidates`) are
  the only persons the pass judges; a contradiction of another person found
  before stays (the user: "we don't hide good contradictions").

## Run long work in the background

The user keeps talking to you during an audit. Start every command that can
take more than a minute or two in the background (`run_in_background`): the
goldens, the replay, dry runs and repairs against prod, the rescore, the
deploy watch. Answer the user
while they run, and report when each one ends.

## Setup

```bash
cd <the mirror checkout> && git checkout main && git pull --rebase
export DBURL="$(host variables --service postgres --kv | grep '^DATABASE_PUBLIC_URL=' | cut -d= -f2-)"
go build -o dm .
```

- On a new machine: the checkout needs its `CLAUDE.local.md` (never committed: it says what `host` is and gives the service ids; copy it from another machine), the host's CLI logged in, and `gh`, `go`, `uv`, `psql`. Nothing else of the audit lives on a machine.
- `dm` against prod: `env DATABASE_URL="$DBURL" ANTHROPIC_API_KEY= ./dm ...`.
  Never from a branch that adds a migration not yet deployed.
- Read-only SQL: `psql "$DBURL" -X -At -F ' | ' -c "..."`.
- Write SQL (approved cleanups only): `scripts/qw.py` of this skill.
- Work in the session's scratchpad directory, in a folder `audit-<date>/`.
- The scripts call the host's CLI as `host`; where it has another name, `export HOST_CLI=<its command>` (and run it from the checkout: a worktree is not linked to the project).

## What one run looks at: the new window and a slice of history

Every run has something to audit. It always covers two things:

1. **The new window**: what the worker produced since the last audit
   (`.claude/skills/audit/scripts/audit_state.sh get last-run`; if there is none, the last 3 days). It shows
   whether the latest code works.
2. **A slice of history**: older data, walked backwards a step per run, so
   that every fact, stance and contradiction is audited in turn under the
   current rules. Most of the data was made by older prompts and code, so that
   is where most of the errors are.

The position in history is a cursor in the database (table `audit_state`,
so a run from any machine goes on where the last one stopped):
`.claude/skills/audit/scripts/audit_state.sh get cursor`, one
line such as `facts_below=152000 stances_below=21000`. If there is none, start
at the newest ids (`max(id)+1` of `facts` and `stance_documents`). Each run
takes the next band below the cursor:

| data | the slice of one run | cursor moves to |
|---|---|---|
| facts | ids from `facts_below - 8000` to `facts_below`; sample ~240 text facts and ~100 votes at random inside the band, ACTIVE facts only (`NOT EXISTS fact_relations duplicate` on the fact: the grouped duplicates are not errors and swamp the sample, 2026-11-01: 161/240) | the band's lower end |
| stances | ids from `stances_below - 1500` to `stances_below`; sample ~70 with 3–40 facts | the band's lower end |
| contradictions | the 40 rows whose LATEST review is the oldest (`reviewed_at` ascending), whatever their verdict, skipping those reviewed in the last 2 days | (no cursor: the order is by review age) |

When a cursor reaches the lowest id, it wraps to the newest ids and starts
again: the rules have changed since. Save the new cursor at the end of the
run (step 6). The new window and the history slice go through the same steps
below; the report gives their error rates side by side, which shows how much
better the current code does than the old one.

## 1. Measure

```bash
psql "$DBURL" -X -At -F ' | ' -v since="'<window start>'" -f .claude/skills/audit/scripts/measure.sql
```

It prints the contradictions and their last verdicts, the new facts per
source, the new entities, and the known failure gauges (Google redirect URLs,
tweets on a profile URL, undated news, sentinel dates, documents without text,
same-quote duplicates, fan-out, stance sizes, API spend). Compare with the last
audit's numbers (`.claude/skills/audit/scripts/audit_state.sh get last-run`): a gauge going up is a
regression to explain before anything else.

An audit covers the whole system, not only the data (the user, 2026-12-20:
"it should be overall encompassing"). Before the reviews and the samples,
every run does the five sections below, in this order, and the report has a
line for each, even when it found nothing:

1. what changed against the days before (the two comparisons);
2. the errors of every service of the host;
3. the extraction: did the pipeline work at all;
4. the outside services the pipeline pays or depends on;
5. the X bot.

### What changed against the days before

```bash
psql "$DBURL" -X -At -F ' | ' -v since="'<window start>'" -f .claude/skills/audit/scripts/trends.sql
.claude/skills/audit/scripts/metrics_compare.sh <monitoring service id> <window start>
```

`trends.sql` reads the application database: per day in the window against
per day in the 14 days before it, for the facts stored per source, the
documents per source and state, the contradictions detected and reviewed, the
collection tasks per plugin and outcome, the requests to the sites per source
and outcome, the LLM calls, failures and cost per task, the maintenance passes
and their hours, the detection (pairs checked, asked of the filter, cleared,
found), the feeds, the digests, the users, likes and reports, then the seats
and the quality gauges. `metrics_compare.sh` reads the monitoring (Prometheus,
through Grafana's API, with the admin password of the monitoring service):
the window against the period of the same length before it, for the HTTP
requests per status and their p95, the slowest paths, the sign-ins, the LLM
requests, retries and p95, the facts extracted and skipped, the task attempts,
the contradiction checks, every decision counter, the database p95, and
whether the monitoring itself scraped.

Both mark with « !! » a ratio under 0.5 or over 2. Read every marked line and
write its cause in the report: a source that stopped (ratio 0), a task that
took the seats (a ratio of 10 or more), a part that is new. A marked line with
no cause is the first thing to investigate. Known readings:

- the detection far above the days before, with extraction far below: the
  seats are free (a source stopped, the queue is empty), the maintenance pass
  runs back to back and the detection works through the pairs it had not
  judged. Expect many new contradictions to review (2026-12-20: 370 000 pairs
  and 47 new rows in three days, after ten days with no detection record);
- `detection pairs_filter_asked` high with `pairs_filtered` near 0 on a day:
  the pair filter did not answer (the GPU box was off); the judge took every
  pair, which costs calls and loses no coverage;
- `facts stored | twitter` or another source at 0: go to « The outside
  services » below before anything else.

A new table, job or metric worth following gets a line in `trends.sql` or in
`metrics_compare.sh` in the same change that adds it.

### The errors of every service

```bash
.claude/skills/audit/scripts/worker_errors.sh <worker service id> <audit folder>/logs
# then each other service of the host (their ids are in CLAUDE.local.md): the API,
# the frontend, the vote's ledger and authority, the monitoring
.claude/skills/audit/scripts/service_errors.sh <service id> <audit folder>/logs-<name>
```

`service_errors.sh` reads the latest deployments of any service and groups
its warnings and errors by message, whatever the log format (Go, Node, Rust,
Grafana). It also prints the deployments it read with their state: a CRASHED
or FAILED deployment in the window is a finding. Known readings outside the
worker:

- API, `Facts of the candidates without a stance … count=N`: a true backlog
  when N is small; it was 97 000 and logged every minute until 2026-12-20,
  when the count included the persons who get no stance by design;
- API, `Failed to compute …`: a query of the API that fails every minute.
  Read its error: `could not resize shared memory segment` is a query too
  wide for the database's shared memory (narrow the query);
- API, `archiver: could not archive URL … archive.org returned N`: the
  archive throttles; expected in bursts;
- frontend, `GET /error.log` and the like: scanners; `POST method not
  allowed`: a bot posting to a page;
- the vote's ledger, `connect failed relay=…`, `the relay refused the
  event`: count the relays that fail against the relays of the poll. One
  relay that works is enough to receive ballots, but a relay that fails for
  the whole window is to be replaced in the poll's next version (the isoloir
  repository);
- the monitoring, `Notify for alerts failed`: an alert fired and its message
  did not go out; find the rule (none is expected, see CLAUDE.md) and the
  cause of the refusal.

Then the worker, in detail.

It reads the warnings and errors of every deployment of the window, without
the seat-limit lines (`LLM unavailable`: every seat at its limit logs about
2 000 lines in 3 minutes, and `host logs -n 300` then shows nothing else),
and groups them by message. Read every group; for each one decide: expected
(the worker waits for a seat reset, a site answers 403 and the fallback reads
it), or a bug. A bug is fixed in step 4 with a test, like a data bug. Known
readings:

- `Rolled back fact after failure during ingestion` in the minutes a seat
  reaches its limit: the facts in flight; their documents are tried again.
- `claude request rejected … credit balance`: the API key is empty; the
  endpoint halts (expected since PR 75). Any OTHER rejected request is a bug.
- `Stripped trailing text from LLM JSON response` /
  `LLM corrected its JSON response`: the model wrote after its JSON. Read the
  `trailing_text`: when it holds a corrected answer the parser must keep the
  last one (fixed for the facts on 2026-11-12: a fact was lost with its
  withdrawn first answer).
- `Skipping fact: canonical_verb … outside the closed enum`, `Skipping invalid
  fact`: a fact lost; more than a few per day is a prompt or parser bug.
- `Failover extractor: all … extractors failed`: per site; compare with the
  dashboard **Sources**.
- `Embeddings request failed` beyond attempt 3: facts lost.
- An error that is none of these: read the lines around it in
  `logs/worker_errors.log` and find its cause before the samples.

### The extraction: did the pipeline work at all?

The last rows of `measure.sql` judge the extraction itself, before the
quality of what it produced. Read them first: a pipeline that failed makes
every other number of the run meaningless, and the quality steps would not
show it (the facts it did make are fine; the loss is what it did not make).
On 2026-11-09 the API's prepaid credit ran out at 00:20 UTC; the API answered
`400 … credit balance is too low`, which the worker took for an error of each
document: 18 000 documents (13 365 news, 4 709 tweets) were tried three times
and marked `failed` in three hours, 102 Twitter tasks ended "done" with 30
facts in all, no alert went out, and it was found the next day by chance.

Stop and fix before anything else when:

- **documents of the window by state**: a source with more `failed` than
  `extracted` documents, or a source with documents and no facts;
- **failed documents of the window by error**: an error that names the LLM
  endpoint, not the document (`LLM API`, `fallback claude-api`, `credit`,
  `unavailable`, `overloaded`, `rate limit`, a timeout) — an outage that
  consumed the documents' attempts. The endpoint must have halted instead
  (`llm.ErrUnavailable`: the plugins put the work back; `claude_batch.go` `do`
  and `callError` classify the API's answers, no Telegram message since 2026-11-14,
  the owner's choice: the logs say it). Fix the classification with a case in
  `TestClaudeAPIEndpoint_CreditErrorStopsTheRun`, then give the documents
  their attempts back (`dm documents retry --match <error text>`, dry run by
  default; `--apply` after the user's yes and once the cause is gone);
- **collection tasks of the window**: tasks `done` with items and no facts
  (`with_items_no_facts`), beyond a few: the task's `last_error` and
  `details` name the first cause;
- **facts per 100 documents**: a source whose yield fell by half against the
  14 days before, with no prompt change to explain it;
- **api spend by phase**: a day where extraction spent little while tasks
  were pending (the worker could not spend: an outage), or the maintenance
  phase absent for two days.

Every such finding is a code fix with a test in step 4 and a line in the
report, even when the data repaired itself since. Also compare the window's
facts per source with the tasks that ran (`collection_tasks`): a plugin that
ran and produced nothing is a bug until explained.

### The outside services

The pipeline depends on services that others run: the search providers, the
page reader, the Twitter reader, the embedding and decision models on the GPU
box, the seats, archive.org. One that stops makes a source silent, and the
data that IS stored looks fine. For each source at 0 or far down in the
comparison, read the `last_error` of its failed tasks and the worker's error
groups, then ask the service itself (its API with our key, without printing
the key; its public page): a notice of closure, an empty credit, a changed
answer. Write in the report, per service: works, out of credit (since when,
what waits), or gone (what replaces it is the owner's decision: file it in bd
with the facts per day the source brought).

On 2026-12-19 the Twitter reader closed for good (HTTP 410,
`service_discontinued`): 3 200 facts a day before, none after, 93 failed
tasks in a day, and nothing but this comparison said so.

### The X bot

The bot is not in this repository. Its audit is the section « Auditing the
bot » of the CLAUDE.md of its private repository: follow it in every run (it
needs the home machine; when the machine cannot be reached, audit what the
database shows and say in the report what was not read). Its findings go in
this audit's report, and a draft on a contradiction reviewed false here is a
finding of step 2.

## 2. Review the contradictions

Take every contradiction with no review, every one whose last verdict is
`debatable` (a rule added since may settle it; the ones reviewed by `xbot` with the note "looks weak to the approver of the X bot" are the user's own doubts from Telegram: review them first and tell the user the verdict of each), and the history slice: the 40
rows whose latest review is the oldest, `real` ones included (a rule added
since may show one is false, and a fact behind it may have been wrongly
extracted). Dump them with their facts, dates and every source quote: (a detail missing from the quote may be in the article: read `source_documents.content` before calling a fact wrong, 2374)

```bash
env DATABASE_URL="$DBURL" ANTHROPIC_API_KEY= ./dm contradictions review sample --reviewer <model> --max 0 > sample.jsonl
# keep the ids that are unreviewed or debatable, then:
DATABASE_URL="$DBURL" uv run -q --with 'psycopg[binary]' python -I .claude/skills/audit/scripts/dump_pairs.py < todo.jsonl > enriched.jsonl
```

Review them yourself, in this session, one person at a time. **No subagents
or forks for the reviews or the samples**: the audit runs on this session's own
billing, never on another account's (the user, 2026-11-06, after five audit
agents hit a weekly limit). Write `contradictions.verdicts.jsonl` (`id`,
`verdict`, `note`; a false note names the cause: extraction error with the
fact id, rule the prompts lack, rule the judge missed, chronology, fan-out
duplicate), `contradictions.facts.jsonl` (`fact_id`, `problem`) and
`contradictions.rules.md` (judgement gaps the prompts do not cover, data bug
patterns).

Check every id has one verdict, then record:

```bash
env DATABASE_URL="$DBURL" ANTHROPIC_API_KEY= ./dm contradictions review record --reviewer claude-<model> < contradictions.verdicts.jsonl
```

## 3. Audit samples

After step 2, audit each sample yourself (no subagents), writing
`<sample>.audit.jsonl` and a short patterns note. Draw each sample from the
new window and from the history band, about half and half (all from the band
when the window is empty), and tag every row with where it came from:

| sample | size | what to judge |
|---|---|---|
| text facts (news, twitter, viepublique, debates) | ~240 random | against the quote: misattribution, gloss, wrong date, not a position, wrong entity, duplicate, garbled. Before calling a fact a gloss, read the article (`source_documents.content`): a plain report of what the person asks or did is not a gloss, even outside the quote (2374) |
| votes (`assemblee_law_page`) | ~100 recent | against the scrutin record: wrong object, inverted, garbled, unclear; read `backend/plugins/frpolitics/` for the cause |
| debates (`assemblee_debat`) | ~45 recent | speaker of the words, procedural talk, duplicates |
| stances | ~70 of the main persons, 3–40 facts | mixed subjects, strays, label, summary vs facts, duplicates, missed contradictions |
| new entities | all non-human since the window | political, advocacy (kept), state organ, company, foreign state, foreign party, junk |

Draw the fact samples with `scripts/samples.sql` (its header gives the
variables). In a stance, a fact grouped as a duplicate
(`fact_relations.relation_type = 'duplicate'`) is not shown on the site: leave
them out of the dump, or half of the stances look full of repeats (2026-11-16).

Report each sample as an error rate by type. A type above about 3 % is a
pattern to fix in step 4; below, note it.

### One bad row means a search of the whole database

A bad fact or a false contradiction found in a sample or a review is one
instance of a pattern. Before step 4, look for the same pattern over every
row, not only the sample (the user, 2026-11-12: "anything you find not good
on a contradiction or a fact you fix it for the whole db"): write the query
that would have found the row, run it over the candidates (over everyone
when it is cheap), read what it returns, and put every row it confirms in the
cleanup of step 5. Keep the query when it will serve again
(`scripts/sweep_unnamed.sql`: the candidates' news facts whose article never
names them). Queries that paid off: an article that never names the person
(misattribution); a source on a social network read through the news search
(`instagram.com`, `facebook.com`: the page does not say whose post it is);
an agenda line stored as a position (« sera l'invité de », « a donné
rendez-vous sur »); HTML entities left in a quote (`&#xE9;`); a fact text
that dates a past event after its source (`published_at` of a live page is
the day the page was created); a fact on a video page whose address does not
name the person (`/videos/` in the URL: the headline of another video, dated
at the page's date); a fact text that gives the current year to a day and
month of an article of an earlier year (« le 27 octobre 2026 » from an
article of 2025: extracted before the article's date was the reference); a
fact source dated after the day it was stored (`published_at > scraped_at`:
a fact of June on a tweet of October, the tweet redate matched it to a tweet
that does not hold its quote); a news page whose stored date differs from the
date written in its URL (a search label « il y a 1 mois » read as a day).

### Every wrong row gets its cause, written down

Before step 4, write `causes.md` in the audit folder: one line per false
contradiction and per wrong fact, vote, stance or entity (the user,
2026-11-14: "explain why contradictions were false and investigate if that
deserves a new golden entry and a change in prompt or logic, and the same for
the invalid facts"). A verdict alone is not enough; each line answers:

1. **What is wrong**, in one sentence a reader of the site would accept.
2. **Which stage made it**: the page text (fetch, extractor: read
   `source_documents.content` around the quote), the extraction prompt, the
   grounding, the statement date, the entity validator, the vote resolver
   (`backend/plugins/frpolitics`), the stance judge, the verify judge. Read
   the code or the prompt of that stage; do not guess from the row.
3. **Was it already covered?** Read the WHOLE rulebook before answering
   (`false_positives.txt`, `contradiction.go`, `verify.go`,
   `fact_extraction.go`), not a search for a keyword: on 2026-11-14 a case
   called "no rule" was one clause away from an existing rule, and a pair
   reviewed real was the very example of another (ONE ACT, TWO DESCRIPTIONS).
   A case close to an existing rule WIDENS that rule (a clause, an example);
   a new rule is for a case no rule is near. The rulebook is read at every
   judgement: it must not grow by a sentence per audit. A rule that existed when the row was made and was not
   applied needs a golden from this row (the rule is not enough as written); no
   rule: a rule and a golden; a code path: a fix and a unit test; a row made
   before the rule that covers it: nothing new, say which rule.
4. **How many more**: the sweep of "One bad row means a search of the whole
   database", with its count.
5. **The decision**: the change shipped in step 4, or the bd issue with the
   numbers when the fix is a design change, or "one-off, noted" with the
   reason. "Below 3 %" is a reason not to fix now only after 1 to 4 are
   answered: a rare row with a systematic cause (a ballot matched to another
   bill's amendment, a teaser of another article dated at the page's date) is
   fixed whatever its rate.

The report gives this list as a table (row, what is wrong, stage, covered
before?, sweep count, decision).

## 4. Fix — the part that makes the next audit shorter

Branch: `git checkout -b fix/review-<MMDD>`.

For each **judgement gap** (a false row no current rule explains):
1. A rule in `false_positives.txt` under an existing `[bucket]` token (the
   auditor's enum is closed; no `%` in that file). Nothing goes in
   `contradiction.go`: the stance judge only FINDS candidates, and every
   pair it flags is checked by the verifier, which reads the catalog. Its
   short copy of the NO rules was removed on 2026-11-15 after a replay of
   197 production cases gave the same flags, verifier calls and real
   contradictions kept with and without it (`TestAnalyzeReplay`). A change
   to `contradiction.go` is for a contradiction the judge does not FIND.
2. A golden in `backend/contradiction/testdata/verify_cases.yaml` built from
   the real pair (`FP_<id>_<person>_<what>`, `expect: drop`, the dates).
3. A child issue of the epic `mirror-ds6` (keep the epic open).

For each **data bug** (a wrong date, URL, duplicate or entity from code):
find the root cause in the code, fix it there with a unit test, and write the
repair of the stored rows as a `dm` command with a dry run by default (examples
in the repo: `dm plugin twitter redate`, `dm facts resolve-redirects`).
Extraction rules go in `backend/promptrules/fact_extraction.go` with a case in
`backend/categorizer/openai_extractor_test.go`.

A finding that needs a design decision (the catch-all stances, the fan-out of
one fact) is filed in bd with the numbers and named in the report, not patched
in a rush.

Then the goldens, on the Batches API (15–40 min per batch; a cut run leaves
`batches/*.json` that the next run collects):

```bash
export ANTHROPIC_API_KEY="$(host variables --service worker --kv | grep '^ANTHROPIC_API_KEY=' | cut -d= -f2-)"
env OPEN_AI_KEY=unused OPEN_AI_API=http://127.0.0.1:1/v1 OPEN_AI_CHAT_MODEL=mirror-llm \
  go test ./backend/contradiction -run 'TestVerifyGolden|TestAuditGolden' -count=1 -v -parallel 1000 -timeout 180m \
  -args -llm-claude claude-sonnet-5-5 -llm-claude-models verify=claude-opus-5-5,audit=claude-opus-5-5 \
  -llm-claude-store <dir> -llm-claude-max-usd 30
# and TestAnalyzeGolden (./backend/core) and the extraction tests touched (./backend/categorizer)
```

Subtests sit under `TestVerifyGolden/cases/<name>`. Run them in the
background and keep working. A golden that fails on a defensible reading is
dropped with its rule rather than forced. `go vet ./...` and the unit tests of
the changed packages must pass (the storage time-zone test is a known failure).

Ship: commit (end the message with the attribution line the session gives),
push, `gh pr create` with the summary and the golden table, `gh pr merge
--merge --delete-branch`. The merge on main deploys `mirror` and `worker` by
itself: do not run `host up` or `host redeploy` on top (that built the
same commit twice and restarted the worker twice per merge, cancelling the
tasks in flight). Watch with `host deployment list --service worker` until
the merge commit is SUCCESS.

## 5. Cleanup — prepared, then the user's call

Write one script in the audit folder that does, in this order: delete the bad
facts (`printf 'y\n' | ./dm facts delete --ids ...`; their contradictions go
with them, and the facts are remembered in `removed_facts`: an extraction of their document does not store them again), dismiss the false rows (`./dm contradictions dismiss --ids ...`,
which also stops their re-detection), run the repairs with `--apply`, delete
the entities the user agreed are out of scope, then `./dm persons rescore`
(retry it: the public URL resets connections and deadlocks with the worker).
Show the counts and ask. On a yes, run it in the background and report what it
printed.

## 6. Report and close

The report, in this order, short:
1. The gauges of step 1 against the last audit, and the history band audited
   (ids and dates it covers). Then one line each, even for « nothing found »:
   what the two comparisons marked and why; the errors of each service of the
   host; the extraction; the outside services (works, out of credit, gone);
   the X bot.
2. Contradictions: real / debatable / false, and the causes of the false ones,
   new rows and re-reviewed old rows apart.
3. Each sample's error rate by type, new window and history band side by side,
   with two examples, then the table of causes (`causes.md`): every wrong
   row, the stage that made it, and what was changed for it.
4. What was fixed (rules, code, goldens table), the PR and the deploy.
5. What waits for the user: the cleanup script, decisions to take.
6. The bd issues filed.

Record the run for the history (Grafana, dashboard **Quality**: error rate per
run, table of the runs). It reads the folder, so every `*.audit.jsonl` row must
carry `tag` (`window` or `band`) and `verdict` (`ok`, or the error type):

```bash
DATABASE_URL="$DBURL" uv run -q --with 'psycopg[binary]' python -I \
  .claude/skills/audit/scripts/audit_record.py --dir <audit folder> --at <UTC timestamp> --apply
```

Then save what the next run needs, in the database:

```bash
.claude/skills/audit/scripts/audit_state.sh set last-run "<UTC timestamp>: <the gauges in one line>"
.claude/skills/audit/scripts/audit_state.sh set cursor "facts_below=<N> stances_below=<M> (run of <date>)"
```

Then `git pull --rebase`, `git push`, `git status`.
