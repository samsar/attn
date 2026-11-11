package statement

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCheck(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{"SELECT 1", "SELECT 1"},
		{"select * from agents;", "select * from agents"},
		{"  WITH x AS (SELECT 1) SELECT * FROM x ; ;\n", "  WITH x AS (SELECT 1) SELECT * FROM x"},
		{"SELECT ';' -- PRAGMA query_only = 0; DROP", "SELECT ';'"},
		{"/* a comment; first */ SELECT \"a;b\", `c;d`, [e;f] FROM t /* trailing; */", "/* a comment; first */ SELECT \"a;b\", `c;d`, [e;f] FROM t"},
		{"SELECT 'it''s; here'", "SELECT 'it''s; here'"},
		{"SELECT\t1\nFROM t", "SELECT\t1\nFROM t"},
		{"SELECT 1 /* never closed; PRAGMA x", "SELECT 1"},
		{"SELECT(1)", "SELECT(1)"},
		{"SELECT x'00ff'", "SELECT x'00ff'"},
		{"SELECT json_extract(payload, '$.a?') AS \"a:b\", [c@d] -- $e(')\n", "SELECT json_extract(payload, '$.a?') AS \"a:b\", [c@d]"},
		{"with recursive n(i) as (select 1 union all select i+1 from n limit 3) select i from n", "with recursive n(i) as (select 1 union all select i+1 from n limit 3) select i from n"},
	} {
		got, err := Check(tt.in)
		if err != nil || got != tt.want {
			t.Errorf("Check(%q) = %q, %v; want %q", tt.in, got, err, tt.want)
		}
	}
	for _, in := range []string{
		"", "   ", ";", " ; ; ", "-- only a comment", "/* only */",
		"SELECT 1; SELECT 2", "SELECT 1; PRAGMA query_only = 0", "PRAGMA query_only = 0", "pragma table_info(agents)",
		"ATTACH DATABASE '/etc/passwd' AS p", "DETACH DATABASE main", "VACUUM INTO '/tmp/x.db'", "VACUUM", "EXPLAIN SELECT 1",
		"EXPLAIN QUERY PLAN SELECT 1", "DELETE FROM events", "INSERT INTO agents VALUES (1)", "UPDATE agents SET id = 1",
		"DROP TABLE agents", "CREATE TABLE x (a)", "REINDEX", "ANALYZE", "VALUES (1)", "BEGIN", "SELECTx", "WITHOUT",
		"SELECT 'open", "SELECT \"open", "SELECT [open", "SELECT `open", "SELECT 1\x00; DROP TABLE agents",
		"'SELECT'", "(SELECT 1)", "SELECT 1;\nPRAGMA writable_schema = 1",
		"SELECT $a(')) LIMIT 1) SELECT 1 ;PRAGMA query_only=0;SELECT ')", "SELECT @a(';PRAGMA x;')", "SELECT :a(';PRAGMA x;')",
		"SELECT #a(';PRAGMA x;')", "SELECT ?", "SELECT ?1", "SELECT :name", "SELECT @name", "SELECT $name", "SELECT a$b FROM t",
		"SELECT '" + strings.Repeat("x", MaxBytes) + "'",
	} {
		if got, err := Check(in); !errors.Is(err, ErrRefused) {
			t.Errorf("Check(%q) = %q, %v; want it refused", in, got, err)
		}
	}
}

// FuzzStatement checks that Check never panics, and that any statement it
// accepts is a prefix of the input, starts with SELECT or WITH, and has no
// NUL and no ; or parameter outside comments and quoted text, so SQLite
// reads it as one statement.
func FuzzStatement(f *testing.F) {
	for _, seed := range []string{
		"SELECT 1", "SELECT 1; SELECT 2", "SELECT ';'", "SELECT 1 -- ;", "/* ; */ SELECT 1", "WITH x AS (SELECT 1) SELECT * FROM x;",
		"SELECT 'a''b'", "SELECT \"a\"\"b\"", "SELECT [a;b]", "SELECT `a``b`", "PRAGMA x", "  ;", "SELECT 1\x00;",
		"SELECT 1 /* open", "SELECT 'open", "select\n1\n;\n-- end", "SELECT $a(')) LIMIT 1) SELECT 1 ;PRAGMA x;SELECT ')",
		"SELECT ?", "SELECT '$.a' -- $b(')",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got, err := Check(s)
		if err != nil {
			if !errors.Is(err, ErrRefused) {
				t.Fatalf("Check(%q): %v, not a refusal", s, err)
			}
			return
		}
		if !strings.HasPrefix(s, got) || strings.ContainsRune(got, 0) || len(got) > MaxBytes {
			t.Fatalf("Check(%q) = %q: not a prefix, or a NUL in it", s, got)
		}
		code, ok := codeOf(got)
		if !ok {
			t.Fatalf("Check(%q) = %q, which leaves a quote open", s, got)
		}
		if strings.ContainsRune(code, ';') || strings.ContainsAny(code, parameterMarks) {
			t.Fatalf("Check(%q) = %q, with a ; or a parameter outside quotes and comments", s, got)
		}
		first := strings.ToUpper(strings.TrimSpace(code))
		if !strings.HasPrefix(first, "SELECT") && !strings.HasPrefix(first, "WITH") {
			t.Fatalf("Check(%q) = %q, which begins with neither SELECT nor WITH", s, got)
		}
		if strings.HasSuffix(strings.TrimRight(code, " "), " ") || utf8.ValidString(s) && !utf8.ValidString(got) {
			t.Fatalf("Check(%q) = %q, ending in space or cut inside a character", s, got)
		}
		again, err := Check(got)
		if err != nil || again != got {
			t.Fatalf("Check(%q) = %q, which it then reads as %q, %v", s, got, again, err)
		}
	})
}
