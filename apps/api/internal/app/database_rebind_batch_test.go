package app

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

func TestRebindPostgresBatchNumbering(t *testing.T) {
	const prefix = `SELECT '?', "?", $$?$$, $body$?$body$, data ?| array['x'], data ?& array['y'], data ?? 'x' /* ? /* ? */ ? */ FROM t -- ?
WHERE id IN (`
	const reboundPrefix = `SELECT '?', "?", $$?$$, $body$?$body$, data ?| array['x'], data ?& array['y'], data ? 'x' /* ? /* ? */ ? */ FROM t -- ?
WHERE id IN (`
	for _, count := range []int{1, 9, 10, 99, 100, 500, 999, 1000, 10000} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			query := prefix + strings.TrimSuffix(strings.Repeat("?,", count), ",") + ") AND user_id = ?"
			var want strings.Builder
			want.WriteString(reboundPrefix)
			for i := 1; i <= count; i++ {
				if i > 1 {
					want.WriteByte(',')
				}
				fmt.Fprintf(&want, "$%d", i)
			}
			fmt.Fprintf(&want, ") AND user_id = $%d", count+1)
			if got := rebindPostgres(query); got != want.String() {
				t.Fatalf("batch %d: output length=%d, expected length=%d or numbering differs", count, len(got), want.Len())
			}
		})
	}
}

var postgresRebindBenchmarkResult string

func BenchmarkRebindPostgresBatch(b *testing.B) {
	for _, count := range []int{1, 10, 100, 500, 1000, 10000} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			query := "SELECT id FROM messages WHERE id IN (" + strings.TrimSuffix(strings.Repeat("?,", count), ",") + ")"
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				postgresRebindBenchmarkResult = rebindPostgres(query)
			}
		})
	}
	b.Run("quoted_questions", func(b *testing.B) {
		query := "SELECT '" + strings.Repeat("?", 1000) + "', ?"
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			postgresRebindBenchmarkResult = rebindPostgres(query)
		}
	})
}
