package execrepl_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/wentf9/xops-cli/internal/entry/execrepl"
)

func TestParseArgvLine_ValidCases(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want []string
	}{
		{
			name: "empty",
			raw:  "",
			want: nil,
		},
		{
			name: "whitespace_only",
			raw:  "   \t  ",
			want: nil,
		},
		{
			name: "simple_words",
			raw:  "ls -la /var/log",
			want: []string{"ls", "-la", "/var/log"},
		},
		{
			name: "single_quotes_literal",
			raw:  `echo 'hello world' '$HOME' 'a\nb'`,
			want: []string{"echo", "hello world", "$HOME", `a\nb`},
		},
		{
			name: "double_quotes_escapes",
			raw:  `printf "%s" "a\"b\\c\$d\` + "`" + `e" "\n\d"`,
			want: []string{"printf", "%s", `a"b\c$d` + "`" + `e`, `\n\d`},
		},
		{
			name: "unquoted_backslash_escapes",
			raw:  `echo hello\ world a\'b a\"b a\\b \中`,
			want: []string{"echo", "hello world", "a'b", `a"b`, `a\b`, "中"},
		},
		{
			name: "adjacent_concatenation",
			raw:  `foo'bar'"baz"\ qux 'a'b"c"`,
			want: []string{"foobarbaz qux", "abc"},
		},
		{
			name: "empty_quoted_args",
			raw:  `cmd "" '' foo "" ''`,
			want: []string{"cmd", "", "", "foo", "", ""},
		},
		{
			name: "hash_is_literal_arg",
			raw:  `grep #define /tmp/file.c`,
			want: []string{"grep", "#define", "/tmp/file.c"},
		},
		{
			name: "utf8_quoted",
			raw:  `echo '你好 世界' "日志"`,
			want: []string{"echo", "你好 世界", "日志"},
		},
		{
			name: "posix_single_quote_escape_idiom",
			raw:  `echo 'a'\''b' ""''`,
			want: []string{"echo", "a'b", ""},
		},
		{
			name: "double_quotes_trailing_escaped_backslash",
			raw:  `echo "foo\\" bar`,
			want: []string{"echo", `foo\`, "bar"},
		},
		{
			name: "unicode_non_ascii_whitespace_splits_unquoted_and_preserved_in_quotes",
			raw:  "echo\u00a0hello\u3000world 'a\u00a0b'",
			want: []string{"echo", "hello", "world", "a\u00a0b"},
		},
		{
			name: "raw_invalid_utf8_bytes_preserved_verbatim",
			raw:  "echo \xff \\\xfe '\xff\x80' \"\xfe\x81\"",
			want: []string{"echo", "\xff", "\xfe", "\xff\x80", "\xfe\x81"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := execrepl.ParseArgvLine(tc.raw)
			if err != nil {
				t.Fatalf("ParseArgvLine(%q) unexpected err: %v", tc.raw, err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("ParseArgvLine(%q) = %#v, want %#v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestParseArgvLine_Errors(t *testing.T) {
	badInputs := []string{
		`'unclosed single`,
		`"unclosed double`,
		`echo "escaped quote at end\"`,
		`echo "escaped backslash then quote\\\"`,
		`echo dangling\`,
		`echo "dangling inside double\`,
		`foo'bar`,
	}
	for _, raw := range badInputs {
		got, err := execrepl.ParseArgvLine(raw)
		if !errors.Is(err, execrepl.ErrSyntax) {
			t.Errorf("ParseArgvLine(%q) = (%#v, %v), want ErrSyntax", raw, got, err)
		}
	}
}
