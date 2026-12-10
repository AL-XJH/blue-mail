package app

import "testing"

// PG 默认 standard_conforming_strings=on，普通 '...' 里的反斜杠不是转义符；
// 只有 E'...' 才按转义处理，否则 ESCAPE '\' 这类查询会吞掉收尾引号。
func TestRebindPostgresStringLiteralEscapes(t *testing.T) {
	cases := []struct {
		name  string
		query string
		want  string
	}{
		{
			name:  "plain literal ending in backslash",
			query: `SELECT 1 WHERE path = 'C:\' AND id = ?`,
			want:  `SELECT 1 WHERE path = 'C:\' AND id = $1`,
		},
		{
			name:  "escape clause",
			query: `SELECT 1 FROM t WHERE name LIKE ? ESCAPE '\' AND id = ?`,
			want:  `SELECT 1 FROM t WHERE name LIKE $1 ESCAPE '\' AND id = $2`,
		},
		{
			name:  "e string keeps backslash escapes",
			query: `SELECT E'a\'b' AS x, ?`,
			want:  `SELECT E'a\'b' AS x, $1`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := rebindPostgres(tc.query); got != tc.want {
				t.Fatalf("rebindPostgres(%q) = %q, want %q", tc.query, got, tc.want)
			}
		})
	}
}
