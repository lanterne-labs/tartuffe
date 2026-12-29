//go:build llmeval

package twitter

import (
	"bufio"
	"encoding/json"
	"flag"
	"os"
	"testing"
	"time"

	"digital-mirror/backend"
	"digital-mirror/backend/categorizer"
	"digital-mirror/backend/extractor"
	"digital-mirror/backend/llm"
	"digital-mirror/backend/llmtest"
	"digital-mirror/backend/promptrules"
)

var (
	extractDocs = flag.String("extract-docs", "", "extraction eval: JSONL file of the documents (extractEvalDoc)")
	extractOut  = flag.String("extract-out", "", "extraction eval: JSONL file the results are written to")
)

// extractEvalDoc is one document of the extraction eval: a news page (Content,
// Published) or a batch of tweets of one person (Tweets).
type extractEvalDoc struct {
	ID        string     `json:"id"`
	Person    string     `json:"person"`
	Parties   []string   `json:"parties,omitempty"`
	URL       string     `json:"url"`
	Published *time.Time `json:"published,omitempty"`
	Content   string     `json:"content,omitempty"`
	Tweets    []Tweet    `json:"tweets,omitempty"`
}

// extractEvalResult is what one model gave for one document.
type extractEvalResult struct {
	ID      string         `json:"id"`
	Seconds float64        `json:"seconds"`
	Error   string         `json:"error,omitempty"`
	Facts   []backend.Fact `json:"facts"`
}

// TestExtractionEval runs the extraction of the news and of the tweets, as the
// two plugins call it, over the documents of -extract-docs and writes the
// facts of each to -extract-out. It judges nothing: run it once per model on
// the same documents, then compare the files.
//
//	go test -tags llmeval ./backend/plugins/twitter -run TestExtractionEval -v -timeout 6h \
//	    -args -extract-docs=docs.jsonl -extract-out=qwen.jsonl -llm-api=... -llm-model=...
func TestExtractionEval(t *testing.T) {
	if *extractDocs == "" || *extractOut == "" {
		t.Skip("-extract-docs and -extract-out are not set")
	}
	docs := readExtractDocs(t, *extractDocs)
	llmtest.Setup(t)
	ext, err := categorizer.NewOpenAIExtractorFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(*extractOut)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	enc := json.NewEncoder(out)

	ctx, cancel := llmtest.Context(t)
	defer cancel()
	t.Logf("context of an extraction call: %d tokens", llm.ContextTokens(llm.TaskExtract))
	failed := 0
	for _, d := range docs {
		start := time.Now()
		var facts []backend.Fact
		var err error
		if len(d.Tweets) > 0 {
			facts, err = ext.ExtractFactsWithConfig(ctx, promptrules.FactExtractorConfig{
				TargetName: d.Person, SourceURL: d.URL, Content: formatTweetBatch(d.Tweets), PluginInstructions: pluginInstructions,
			})
		} else {
			content := extractor.ExtractedContent{URL: d.URL, Content: d.Content, DatePublished: d.Published}
			if len(d.Parties) > 0 {
				facts, err = ext.ExtractFactsForPersonWithParties(ctx, d.Person, d.Parties, content)
			} else {
				facts, err = ext.ExtractFactsWithType(ctx, d.Person, "person", content)
			}
		}
		r := extractEvalResult{ID: d.ID, Seconds: time.Since(start).Seconds(), Facts: facts}
		if err != nil {
			r.Error = err.Error()
			failed++
		}
		if err := enc.Encode(r); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %d facts in %.1f s, error %q", d.ID, len(facts), r.Seconds, r.Error)
	}
	t.Logf("=== EXTRACTION EVAL: %d documents, %d failed", len(docs), failed)
}

func readExtractDocs(t *testing.T, path string) []extractEvalDoc {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var docs []extractEvalDoc
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var d extractEvalDoc
		if err := json.Unmarshal(sc.Bytes(), &d); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if d.ID == "" || d.Person == "" || (d.Content == "") == (len(d.Tweets) == 0) {
			t.Fatalf("%s: document %q needs an id, a person, and either content or tweets", path, d.ID)
		}
		docs = append(docs, d)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return docs
}
