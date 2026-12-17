package cmd

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/joho/godotenv"
	"github.com/spf13/cobra"

	"digital-mirror/backend/deps"
	"digital-mirror/backend/extractor"
)

// documentsDisplacedLeadCmd repairs the pages stored with the summary of
// another article before their own text (extractor.stripDisplacedLead keeps
// new pages clean since 2026-12-17). It reads each page of the host again,
// finds where the page's own text starts in the stored text, and lists the
// facts whose quote is only in what comes before: they are news of the day
// the page was read, dated at the page's date. --apply removes the lead from
// the stored text; the facts are deleted with `dm facts delete --ids`.
var documentsDisplacedLeadCmd = &cobra.Command{
	Use:   "displaced-lead --host <host>",
	Short: "Find the stored pages that open with the summary of another article, and the facts taken from it",
	RunE:  runDocumentsDisplacedLead,
}

func init() {
	documentsCmd.AddCommand(documentsDisplacedLeadCmd)
	documentsDisplacedLeadCmd.Flags().String("host", "", "the site, as in the URLs (www.publicsenat.fr)")
	documentsDisplacedLeadCmd.Flags().Int("limit", 0, "read at most this many pages (0: all)")
	documentsDisplacedLeadCmd.Flags().Bool("apply", false, "remove the lead from the stored texts (default: list only)")
	_ = documentsDisplacedLeadCmd.MarkFlagRequired("host")
}

// quoteProbe is how much of a quote is looked up in the page's text.
const quoteProbe = 40

func runDocumentsDisplacedLead(cmd *cobra.Command, args []string) error {
	_ = godotenv.Load()
	ctx := context.Background()
	host, _ := cmd.Flags().GetString("host")
	limit, _ := cmd.Flags().GetInt("limit")
	apply, _ := cmd.Flags().GetBool("apply")

	storer, err := deps.OpenStorer(ctx)
	if err != nil {
		return fmt.Errorf("failed to initialize database: %w", err)
	}
	defer storer.Close()
	reader, err := extractor.NewExtractorFromType("local")
	if err != nil {
		return fmt.Errorf("local extractor: %w", err)
	}

	docs, err := storer.ListDocumentTextsOfHost(ctx, "news", host, limit)
	if err != nil {
		return err
	}
	var factIDs []int64
	seen := map[int64]bool{}
	withLead, unread := 0, 0
	for _, d := range docs {
		page, err := reader.ExtractContent(d.URL)
		if err != nil {
			unread++
			fmt.Fprintf(cmd.ErrOrStderr(), "not read: %s: %v\n", d.URL, err)
			continue
		}
		n := extractor.LeadBefore(d.Content, page.Content)
		if n == 0 {
			continue
		}
		withLead++
		lead, rest := d.Content[:n], d.Content[n:]
		quotes, err := storer.ListFactQuotesOfURL(ctx, d.URL)
		if err != nil {
			return err
		}
		var ids []string
		for _, q := range quotes {
			probe := []rune(strings.TrimSpace(q.Quote))
			if len(probe) < quoteProbe/2 {
				continue
			}
			if len(probe) > quoteProbe {
				probe = probe[:quoteProbe]
			}
			if strings.Contains(lead, string(probe)) && !strings.Contains(rest, string(probe)) {
				ids = append(ids, strconv.FormatInt(q.FactID, 10))
				if !seen[q.FactID] {
					seen[q.FactID] = true
					factIDs = append(factIDs, q.FactID)
				}
			}
		}
		fmt.Fprintf(cmd.OutOrStdout(), "document %d: %d bytes of lead, facts [%s] %s\n", d.ID, n, strings.Join(ids, ","), d.URL)
		if apply {
			if err := storer.SetDocumentContent(ctx, d.ID, strings.TrimSpace(rest), nil); err != nil {
				return err
			}
		}
	}
	sort.Slice(factIDs, func(i, j int) bool { return factIDs[i] < factIDs[j] })
	ids := make([]string, len(factIDs))
	for i, id := range factIDs {
		ids[i] = strconv.FormatInt(id, 10)
	}
	verb := "would lose"
	if apply {
		verb = "lost"
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%d pages read, %d not read, %d %s a lead; %d facts come from a lead\n", len(docs)-unread, unread, withLead, verb, len(ids))
	if len(ids) > 0 {
		fmt.Fprintf(cmd.OutOrStdout(), "fact ids: %s\n", strings.Join(ids, ","))
	}
	return nil
}
