package sqlite_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/raven-clown/transponder/internal/store"
)

// BenchmarkSumUsage is what the admin API's usage totals cost over 100,000 records.
func BenchmarkSumUsage(b *testing.B) {
	db := benchDB(b)
	ctx := context.Background()
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	// In one transaction, or the setup takes longer than the benchmark.
	_, err := db.UpdateConfig(ctx, func(ctx context.Context) error {
		for i := range 100_000 {
			r := benchRecord()
			r.Time = start.Add(time.Duration(i) * 20 * time.Second)
			r.User = fmt.Sprintf("user-%d", i%50)
			r.Teams = []string{"platform", fmt.Sprintf("team-%d", i%5)}
			if err := db.RecordUsage(ctx, r); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		b.Fatal(err)
	}
	for _, groupBy := range []string{"user", "team", "day"} {
		b.Run(groupBy, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := db.SumUsage(ctx, store.UsageQuery{OrgID: store.DefaultOrg, From: start}, groupBy); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
