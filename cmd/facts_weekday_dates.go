package cmd

import (
	"context"
	"fmt"
	"time"

	"github.com/joho/godotenv"
	"github.com/spf13/cobra"

	"digital-mirror/backend"
	"digital-mirror/backend/categorizer"
	"digital-mirror/backend/deps"
)

// factsWeekdayDatesCmd corrects the stored fact texts whose weekday is not
// the weekday of the day written beside it ("samedi 4 octobre 2026", a
// Sunday): the day becomes the nearest day that has the weekday (1 or 2 days away), and a
// statement date that was the wrong day moves with it. New facts are
// corrected at extraction (categorizer.weekdayDates); this repairs the ones
// stored before (audit of 2026-12-15: 67 facts).
var factsWeekdayDatesCmd = &cobra.Command{
	Use:   "weekday-dates",
	Short: "Correct the dates of stored fact texts whose weekday does not match",
	RunE:  runFactsWeekdayDates,
}

func init() {
	factsCmd.AddCommand(factsWeekdayDatesCmd)
	factsWeekdayDatesCmd.Flags().Bool("apply", false, "write the corrected texts and statement dates (default: report only)")
}

func runFactsWeekdayDates(cmd *cobra.Command, args []string) error {
	_ = godotenv.Load()
	ctx := context.Background()
	apply, _ := cmd.Flags().GetBool("apply")

	storer, err := deps.OpenStorer(ctx)
	if err != nil {
		return fmt.Errorf("failed to initialize database: %w", err)
	}
	defer storer.Close()

	facts, err := storer.ListFactsWithWeekdayDates(ctx)
	if err != nil {
		return err
	}
	changed, dates, written := 0, 0, 0
	for _, f := range facts {
		text, shifts := categorizer.WeekdayDates(f.Text)
		if len(shifts) == 0 {
			continue
		}
		changed++
		fmt.Printf("  %d: %s\n", f.ID, text)
		var moved *time.Time
		if f.StatementDay != nil {
			if to, ok := categorizer.ShiftedDay(*f.StatementDay, shifts); ok {
				d := backend.WithDatePrecision(to, backend.DatePrecisionDay)
				moved = &d
				dates++
			}
		}
		if !apply {
			continue
		}
		if err := storer.SetFactText(ctx, f.ID, text); err != nil {
			return err
		}
		if moved != nil {
			if err := storer.SetStatementDate(ctx, f.ID, moved); err != nil {
				return err
			}
		}
		written++
	}
	fmt.Printf("facts with a weekday date: %d; wrong weekday %d (statement dates to move: %d), written %d\n", len(facts), changed, dates, written)
	if !apply {
		fmt.Println("dry run: nothing written (use --apply)")
	}
	return nil
}
