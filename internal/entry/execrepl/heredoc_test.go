package execrepl_test

import (
	"strings"
	"testing"

	"github.com/wentf9/xops-cli/internal/entry/execrepl"
)

func TestMultilineBuffer_SingleLineImmediate(t *testing.T) {
	var buf execrepl.MultilineBuffer
	if buf.Active() || buf.ContinuationPrompt() != "" {
		t.Fatalf("fresh buffer should be idle: active=%v prompt=%q", buf.Active(), buf.ContinuationPrompt())
	}
	block, done := buf.FeedLine("uname -a")
	if !done || block != "uname -a" {
		t.Fatalf("got (%q, %v), want (%q, true)", block, done, "uname -a")
	}
	if buf.Active() || buf.ContinuationPrompt() != "" {
		t.Fatalf("buffer should be idle after completion: active=%v prompt=%q", buf.Active(), buf.ContinuationPrompt())
	}
}

func TestMultilineBuffer_HeredocVariants(t *testing.T) {
	cases := []struct {
		name       string
		lines      []string
		wantPrompt string
		wantBlock  string
	}{
		{
			name:       "unquoted",
			lines:      []string{"cat <<EOF", "hello", "world", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "cat <<EOF\nhello\nworld\nEOF",
		},
		{
			name:       "single_quoted",
			lines:      []string{"cat <<'EOF' >> /etc/hosts", "10.0.0.1 node1", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "cat <<'EOF' >> /etc/hosts\n10.0.0.1 node1\nEOF",
		},
		{
			name:       "double_quoted",
			lines:      []string{`cat <<"END_MARK"`, "line1", "END_MARK"},
			wantPrompt: "heredoc(END_MARK)> ",
			wantBlock:  "cat <<\"END_MARK\"\nline1\nEND_MARK",
		},
		{
			name:       "backslash_escaped",
			lines:      []string{`cat <<\EOF`, "body", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "cat <<\\EOF\nbody\nEOF",
		},
		{
			name:       "strip_tabs_attached",
			lines:      []string{"cat <<-EOF", "\tline1", "  EOF", "\t  EOF", "\t\tEOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "cat <<-EOF\n\tline1\n  EOF\n\t  EOF\n\t\tEOF",
		},
		{
			name:       "strip_tabs_with_space_and_quotes",
			lines:      []string{"cat <<- 'SQL'", "\tSELECT 1;", "\tSQL"},
			wantPrompt: "heredoc(SQL)> ",
			wantBlock:  "cat <<- 'SQL'\n\tSELECT 1;\n\tSQL",
		},
		{
			name:       "composite_quoted_delim",
			lines:      []string{`cat <<'E'"O"\F`, "x", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "cat <<'E'\"O\"\\F\nx\nEOF",
		},
		{
			name:       "fd_prefix_and_pipe",
			lines:      []string{"cat 0<<EOF | grep foo", "foo", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "cat 0<<EOF | grep foo\nfoo\nEOF",
		},
		{
			name:       "command_subst_single_paren",
			lines:      []string{"out=$(cat <<EOF)", "hi", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=$(cat <<EOF)\nhi\nEOF",
		},
		{
			name:       "mid_word_hash_not_comment",
			lines:      []string{"echo $# <<EOF", "body", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo $# <<EOF\nbody\nEOF",
		},
		{
			name:       "heredoc_after_arithmetic",
			lines:      []string{"if (( a << 2 > 8 )); then cat <<EOF", "ok", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "if (( a << 2 > 8 )); then cat <<EOF\nok\nEOF",
		},
		{
			name:       "heredoc_body_ignores_nested_heredoc_and_backslash",
			lines:      []string{"cat <<'EOF'", "nested <<INNER \\", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "cat <<'EOF'\nnested <<INNER \\\nEOF",
		},
		{
			name:       "crlf_normalized",
			lines:      []string{"cat <<EOF\r", "line1\r", "EOF\r"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "cat <<EOF\nline1\nEOF",
		},
		{
			name:       "adjacent_heredocs_no_space",
			lines:      []string{"diff <<A<<B", "A", "B"},
			wantPrompt: "heredoc(A)> ",
			wantBlock:  "diff <<A<<B\nA\nB",
		},
		{
			name:       "double_quoted_cmd_subst_heredoc",
			lines:      []string{`out="$(cat <<'EOF')"`, "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"$(cat <<'EOF')\"\nhello\nEOF",
		},
		{
			name:       "double_quoted_cmd_subst_nested_quotes_and_subshell",
			lines:      []string{`out="$(echo "a << b" && (cat <<EOF))"`, "nested", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"$(echo \"a << b\" && (cat <<EOF))\"\nnested\nEOF",
		},
		{
			name:       "double_quoted_arith_then_cmd_subst_heredoc",
			lines:      []string{`out="$((1 << 2)) $(cat <<'EOF')"`, "body", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"$((1 << 2)) $(cat <<'EOF')\"\nbody\nEOF",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertHeredocSequence(t, tc.lines, tc.wantPrompt, tc.wantBlock)
		})
	}
}

func assertHeredocSequence(t *testing.T, lines []string, wantPrompt, wantBlock string) {
	t.Helper()
	var buf execrepl.MultilineBuffer
	for i, line := range lines {
		block, done := buf.FeedLine(line)
		if i < len(lines)-1 {
			if done || block != "" {
				t.Fatalf("line %d (%q) completed early: (%q, %v)", i, line, block, done)
			}
			if !buf.Active() {
				t.Fatalf("line %d expected Active()=true", i)
			}
			if i == 0 {
				if got := buf.ContinuationPrompt(); got != wantPrompt {
					t.Fatalf("line %d prompt = %q, want %q", i, got, wantPrompt)
				}
			}
			continue
		}
		if !done || block != wantBlock {
			t.Fatalf("final line got (%q, %v), want (%q, true)", block, done, wantBlock)
		}
		if buf.Active() {
			t.Fatal("buffer should be idle after final line")
		}
	}
}

func TestMultilineBuffer_MultipleHeredocsFIFO(t *testing.T) {
	var buf execrepl.MultilineBuffer

	if _, done := buf.FeedLine("diff <<'A' <<'B'"); done {
		t.Fatal("expected pending heredocs A and B")
	}
	if got := buf.ContinuationPrompt(); got != "heredoc(A)> " {
		t.Fatalf("prompt after open = %q, want heredoc(A)> ", got)
	}
	// Seeing B inside A's body must NOT close A or B.
	if _, done := buf.FeedLine("B"); done {
		t.Fatal("B inside A body must not complete")
	}
	if got := buf.ContinuationPrompt(); got != "heredoc(A)> " {
		t.Fatalf("prompt still waiting for A = %q", got)
	}
	if _, done := buf.FeedLine("A"); done {
		t.Fatal("closing A must still wait for B")
	}
	if got := buf.ContinuationPrompt(); got != "heredoc(B)> " {
		t.Fatalf("prompt after closing A = %q, want heredoc(B)> ", got)
	}
	if _, done := buf.FeedLine("second body"); done {
		t.Fatal("still inside B body")
	}
	block, done := buf.FeedLine("B")
	want := "diff <<'A' <<'B'\nB\nA\nsecond body\nB"
	if !done || block != want {
		t.Fatalf("got (%q, %v), want (%q, true)", block, done, want)
	}
}

func TestMultilineBuffer_NoFalseTriggers(t *testing.T) {
	lines := []string{
		`cat <<< "hello"`,
		`cat <<<EOF`,
		`echo <<<<EOF`,
		`echo 'cat <<EOF'`,
		`echo "cat <<EOF"`,
		`echo "escaped \" <<EOF"`,
		`echo \<EOF`,
		`echo \<<EOF`,
		`# cat <<EOF`,
		`echo hi # cat <<EOF`,
		`echo $((1 << 2))`,
		`echo $(( (1 << 2) + (3 << 4) ))`,
		`echo $(( 1 + $((2 << 3)) ))`,
		`(( x = 1 << 4 ))`,
		`(( arr["a)b"] << 2 ))`,
		`echo $((1 << 2)) # comment`,
		`echo "val=$((1 << 2))"`,
		`echo "escaped \$(cat <<EOF)"`,
		`echo "$(echo '<<FAKE')"`,
		`echo "$(echo "<<FAKE")"`,
		`echo "unterminated $(echo 1"`,
		`echo hello \\`,
		`echo 'trailing \`,
		`echo hi # comment \`,
		`echo "escaped \\`,
		`cat <<`,
		`cat << # comment`,
		`cat << ; echo hi`,
		`cat <<'UNCLOSED`,
	}
	for _, line := range lines {
		var buf execrepl.MultilineBuffer
		block, done := buf.FeedLine(line)
		if !done || block != line {
			t.Errorf("line %q falsely triggered continuation: block=%q done=%v prompt=%q", line, block, done, buf.ContinuationPrompt())
		}
		if buf.Active() {
			t.Errorf("line %q left buffer active", line)
		}
	}
}

func TestMultilineBuffer_LineContinuationAndCombinedHeredoc(t *testing.T) {
	var buf execrepl.MultilineBuffer

	// Trailing unescaped backslash outside single quotes/comments.
	if _, done := buf.FeedLine(`echo hello \`); done {
		t.Fatal("expected line continuation")
	}
	if got := buf.ContinuationPrompt(); got != "... " {
		t.Fatalf("prompt = %q, want '... '", got)
	}
	if _, done := buf.FeedLine(`  middle \\\`); done {
		t.Fatal("odd trailing backslashes should keep continuing")
	}
	block, done := buf.FeedLine(`  world`)
	if !done || block != "echo hello \\\n  middle \\\\\\\n  world" {
		t.Fatalf("got (%q, %v)", block, done)
	}

	// Trailing backslash inside double quotes continues.
	if _, done := buf.FeedLine(`echo "hello \`); done {
		t.Fatal("expected continuation inside double quotes")
	}
	block, done = buf.FeedLine(`world"`)
	if !done || block != "echo \"hello \\\nworld\"" {
		t.Fatalf("got (%q, %v)", block, done)
	}

	// Heredoc + trailing backslash on the same command line: command continuation finishes before heredoc body starts.
	if _, done := buf.FeedLine(`cat <<A \`); done {
		t.Fatal("expected continuation before heredoc body")
	}
	if got := buf.ContinuationPrompt(); got != "... " {
		t.Fatalf("prompt during continued heredoc command = %q, want '... '", got)
	}
	if _, done := buf.FeedLine(`  && cat <<B`); done {
		t.Fatal("expected pending heredocs A and B")
	}
	if got := buf.ContinuationPrompt(); got != "heredoc(A)> " {
		t.Fatalf("prompt after continued command = %q, want heredoc(A)> ", got)
	}
	if _, done := buf.FeedLine("A"); done {
		t.Fatal("expected waiting for B")
	}
	if got := buf.ContinuationPrompt(); got != "heredoc(B)> " {
		t.Fatalf("prompt waiting for B = %q", got)
	}
	block, done = buf.FeedLine("B")
	want := "cat <<A \\\n  && cat <<B\nA\nB"
	if !done || block != want {
		t.Fatalf("got (%q, %v), want (%q, true)", block, done, want)
	}
}

func TestMultilineBuffer_ResetAndSanitizedPrompt(t *testing.T) {
	var buf execrepl.MultilineBuffer
	if _, done := buf.FeedLine("cat <<'\x1b[31mEOF'"); done {
		t.Fatal("expected active heredoc")
	}
	prompt := buf.ContinuationPrompt()
	if strings.Contains(prompt, "\x1b") || prompt != "heredoc(EOF)> " {
		t.Fatalf("prompt not sanitized: %q", prompt)
	}
	buf.Reset()
	if buf.Active() || buf.ContinuationPrompt() != "" || buf.ByteLen() != 0 {
		t.Fatalf("Reset did not clear state: active=%v prompt=%q bytes=%d", buf.Active(), buf.ContinuationPrompt(), buf.ByteLen())
	}
}

func TestMultilineBuffer_FeedPasteLineCoalescing(t *testing.T) {
	var buf execrepl.MultilineBuffer
	if _, done := buf.FeedPasteLine("FOO=bar", true); done {
		t.Fatal("should defer completion while moreQueued=true")
	}
	if got := buf.ContinuationPrompt(); got != "... " {
		t.Fatalf("paste continuation prompt = %q, want '... '", got)
	}
	if _, done := buf.FeedPasteLine("cat <<EOF", false); done {
		t.Fatal("heredoc opened on final pasted line must remain active")
	}
	if got := buf.ContinuationPrompt(); got != "heredoc(EOF)> " {
		t.Fatalf("prompt = %q, want heredoc(EOF)> ", got)
	}
	if _, done := buf.FeedLine("hello"); done {
		t.Fatal("still inside heredoc")
	}
	block, done := buf.FeedLine("EOF")
	want := "FOO=bar\ncat <<EOF\nhello\nEOF"
	if !done || block != want {
		t.Fatalf("got (%q, %v), want (%q, true)", block, done, want)
	}
}

func TestMultilineBuffer_QuoteAndContextPreservedAcrossBackslashContinuation(t *testing.T) {
	// Double-quote state persists across trailing backslash so <<EOF on line 2 does NOT false-trigger.
	var buf execrepl.MultilineBuffer
	if _, done := buf.FeedLine(`echo "hello \`); done {
		t.Fatal("expected line continuation inside double quotes")
	}
	block, done := buf.FeedLine(`world <<EOF "`)
	want := "echo \"hello \\\nworld <<EOF \""
	if !done || block != want {
		t.Fatalf("continued double-quote got (%q, %v), want (%q, true)", block, done, want)
	}

	// Closing the double quote on line 2 followed by a real heredoc DOES trigger heredoc(EOF)>.
	if _, done := buf.FeedLine(`echo "hello \`); done {
		t.Fatal("expected line continuation")
	}
	if _, done := buf.FeedLine(`world" && cat <<EOF`); done {
		t.Fatal("expected heredoc after closing continued double quote")
	}
	if got := buf.ContinuationPrompt(); got != "heredoc(EOF)> " {
		t.Fatalf("prompt = %q, want heredoc(EOF)> ", got)
	}
	if _, done := buf.FeedLine("body"); done {
		t.Fatal("still inside heredoc")
	}
	block, done = buf.FeedLine("EOF")
	want = "echo \"hello \\\nworld\" && cat <<EOF\nbody\nEOF"
	if !done || block != want {
		t.Fatalf("continued quote + heredoc got (%q, %v), want (%q, true)", block, done, want)
	}

	// Command substitution inside double quotes continued across backslash before heredoc body.
	if _, done := buf.FeedLine(`out="$(cat <<EOF \`); done {
		t.Fatal("expected continuation inside double-quoted cmd subst")
	}
	if got := buf.ContinuationPrompt(); got != "... " {
		t.Fatalf("prompt = %q, want '... '", got)
	}
	if _, done := buf.FeedLine(`  | tr a-z A-Z)"`); done {
		t.Fatal("expected heredoc after continued cmd subst")
	}
	if got := buf.ContinuationPrompt(); got != "heredoc(EOF)> " {
		t.Fatalf("prompt = %q, want heredoc(EOF)> ", got)
	}
	if _, done := buf.FeedLine("abc"); done {
		t.Fatal("still in heredoc")
	}
	block, done = buf.FeedLine("EOF")
	want = "out=\"$(cat <<EOF \\\n  | tr a-z A-Z)\"\nabc\nEOF"
	if !done || block != want {
		t.Fatalf("continued cmd subst heredoc got (%q, %v), want (%q, true)", block, done, want)
	}

	// Arithmetic bitshift split across trailing backslash must NOT false-trigger heredoc.
	if _, done := buf.FeedLine(`echo $(( 1 \`); done {
		t.Fatal("expected continuation inside arithmetic")
	}
	block, done = buf.FeedLine(`<< 2 ))`)
	want = "echo $(( 1 \\\n<< 2 ))"
	if !done || block != want {
		t.Fatalf("continued arithmetic got (%q, %v), want (%q, true)", block, done, want)
	}
}

func TestMultilineBuffer_PastePreservesFramesAcrossLines(t *testing.T) {
	noTriggerPastes := []struct {
		name  string
		lines []string
	}{
		{
			name:  "multiline_single_quote_with_shift_no_false_heredoc",
			lines: []string{"python3 -c '", "x = 1 << 2", "'"},
		},
		{
			name:  "multiline_double_quote_with_heredoc_text_no_false_trigger",
			lines: []string{`echo "a`, `cat <<EOF`, `b"`},
		},
		{
			name:  "multiline_arith_with_shift_no_false_trigger",
			lines: []string{"echo $((", "  1 << 2", "))"},
		},
		{
			name:  "multiline_case_in_cmdsubst_paste",
			lines: []string{`out="$(case $x in`, `  foo) echo "a << b"`, `  ;;`, `esac)"`},
		},
		{
			name:  "multiline_ansic_paste_no_false_trigger",
			lines: []string{"echo $'line1", "cat <<EOF", "line3'"},
		},
		{
			name:  "multiline_bare_arith_paste_no_false_trigger",
			lines: []string{"((", "  a = 1 << 2", "))"},
		},
	}
	for _, tc := range noTriggerPastes {
		t.Run(tc.name, func(t *testing.T) {
			assertPasteCompletesOnFinalLine(t, tc.lines)
		})
	}
}

func assertPasteCompletesOnFinalLine(t *testing.T, lines []string) {
	t.Helper()
	var buf execrepl.MultilineBuffer
	for i, line := range lines {
		block, done := buf.FeedPasteLine(line, i < len(lines)-1)
		if i < len(lines)-1 {
			if done {
				t.Fatalf("line %d completed early", i)
			}
			continue
		}
		want := strings.Join(lines, "\n")
		if !done || block != want {
			t.Fatalf("got (%q, %v), want (%q, true)", block, done, want)
		}
	}
}

func TestMultilineBuffer_PasteClosesQuoteThenOpensHeredoc(t *testing.T) {
	var buf execrepl.MultilineBuffer
	if _, done := buf.FeedPasteLine(`echo "hello`, true); done {
		t.Fatal("deferred")
	}
	if _, done := buf.FeedPasteLine(`world" && cat <<EOF`, false); done {
		t.Fatal("expected pending heredoc EOF")
	}
	if got := buf.ContinuationPrompt(); got != "heredoc(EOF)> " {
		t.Fatalf("prompt = %q, want heredoc(EOF)> ", got)
	}
	if _, done := buf.FeedLine("body"); done {
		t.Fatal("still inside heredoc")
	}
	block, done := buf.FeedLine("EOF")
	want := "echo \"hello\nworld\" && cat <<EOF\nbody\nEOF"
	if !done || block != want {
		t.Fatalf("got (%q, %v), want (%q, true)", block, done, want)
	}
}

func TestMultilineBuffer_BackslashContinuationInsideHeredocDelimiter(t *testing.T) {
	cases := []struct {
		name      string
		lines     []string
		wantBlock string
	}{
		{
			name:      "split_word_delimiter",
			lines:     []string{`cat <<EO\`, "F", "hello", "EOF"},
			wantBlock: "cat <<EO\\\nF\nhello\nEOF",
		},
		{
			name:      "space_then_backslash_before_delimiter",
			lines:     []string{`cat << \`, "EOF", "hello", "EOF"},
			wantBlock: "cat << \\\nEOF\nhello\nEOF",
		},
		{
			name:      "strip_tabs_before_backslash",
			lines:     []string{`cat <<-\`, "  EOF", "\tbody", "\tEOF"},
			wantBlock: "cat <<-\\\n  EOF\n\tbody\n\tEOF",
		},
		{
			name:      "strip_tabs_dash_on_next_line",
			lines:     []string{`cat <<\`, "-EOF", "\tbody", "\tEOF"},
			wantBlock: "cat <<\\\n-EOF\n\tbody\n\tEOF",
		},
		{
			name:      "delim_trailing_backslash_then_second_heredoc",
			lines:     []string{`cat <<A\`, " && cat <<B", "A", "B"},
			wantBlock: "cat <<A\\\n && cat <<B\nA\nB",
		},
		{
			name:      "double_quoted_delim_continued",
			lines:     []string{`cat <<"EO\`, `F"`, "body", "EOF"},
			wantBlock: "cat <<\"EO\\\nF\"\nbody\nEOF",
		},
		{
			name:      "chained_backslash_continuations",
			lines:     []string{`cat << \`, `\`, "EOF", "body", "EOF"},
			wantBlock: "cat << \\\n\\\nEOF\nbody\nEOF",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf execrepl.MultilineBuffer
			for i, line := range tc.lines {
				block, done := buf.FeedLine(line)
				if i < len(tc.lines)-1 {
					if done {
						t.Fatalf("line %d (%q) completed early: %q", i, line, block)
					}
					continue
				}
				if !done || block != tc.wantBlock {
					t.Fatalf("got (%q, %v), want (%q, true)", block, done, tc.wantBlock)
				}
			}
		})
	}

	// Aborted/invalid continuation after <<\ does not trap.
	for _, pair := range [][2]string{
		{`cat << \`, "# comment"},
		{`cat << \`, "; echo ok"},
		{`cat <<"EO\`, "F"},
	} {
		var buf execrepl.MultilineBuffer
		if _, done := buf.FeedLine(pair[0]); done {
			t.Fatalf("%q should continue", pair[0])
		}
		block, done := buf.FeedLine(pair[1])
		want := pair[0] + "\n" + pair[1]
		if !done || block != want {
			t.Fatalf("pair %q got (%q, %v), want (%q, true)", pair, block, done, want)
		}
	}
}

func TestMultilineBuffer_ANSICParamExpandSubshellCaseAndBackticks(t *testing.T) {
	noTrigger := []string{
		`echo $'it\'s <<EOF ok'`,
		`echo $'unclosed\`,
		`cat <<$'unclosed`,
		`echo ${foo:-<<EOF}`,
		`echo ${foo#<<}`,
		`echo ${foo//<</>>}`,
		`echo "${foo:-"a << b"}"`,
		`echo ${foo:-'a} <<EOF'}`,
		`echo ${foo:-$'a\'} <<EOF'}`,
		`echo ${foo:-a\} <<EOF}`,
		`echo ${foo:-${bar:-<<EOF}}`,
		`out="$(case $x in foo) echo "a << b" ;; esac)"`,
		`out="$(case $x in (foo|bar) echo "a << b" ;; esac)"`,
		`out="$(case $x in foo) echo "a << b"; esac)"`,
		`out="$(case $x in a) case $y in b) echo "a << b" ;; esac ;; esac)"`,
		`out="$(case $x in if) echo "a << b" ;; case) echo "c << d" ;; esac)"`,
		`out="$(case in in in) echo "a << b" ;; esac)"`,
		`out="$(case $x in esac)"`,
		`out="$(case $x in a) (echo hi) ;;& b) echo "a << b" ;& esac)"`,
		`out="$(if true; then case $x in foo) echo "a << b" ;; esac; fi)"`,
		`out="\` + "`" + `cat <<EOF\` + "`" + `"`,
		"out=`echo 'a << b'`",
		`(( arr['a)b'] << 2 ))`,
		`(( arr[$'a\')b'] << 2 ))`,
		`(( ${x:-")"} << 2 ))`,
		`(( arr["${x:-")"}"] << 2 ))`,
		`(( x = "$(echo ")")" << 2 ))`,
		"echo $(( `echo 1` << 2 ))",
		"out=\"$(case `echo foo` in foo) echo \"a << b\" ;; esac)\"",
		"out=\"$(case $x in foo) `echo echo` esac && echo \"a << b\" ;; esac)\"",
		"echo \"`echo \\\"a \\\\\\\" <<EOF\\\"`\"",
	}
	for _, line := range noTrigger {
		var buf execrepl.MultilineBuffer
		block, done := buf.FeedLine(line)
		if !done || block != line {
			t.Errorf("line %q falsely triggered continuation: block=%q done=%v prompt=%q", line, block, done, buf.ContinuationPrompt())
		}
	}

	heredocCases := []struct {
		name       string
		lines      []string
		wantPrompt string
		wantBlock  string
	}{
		{
			name:       "ansic_quote_then_heredoc",
			lines:      []string{`printf $'it\'s\n' && cat <<EOF`, "body", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "printf $'it\\'s\\n' && cat <<EOF\nbody\nEOF",
		},
		{
			name:       "ansic_heredoc_delim_plain",
			lines:      []string{`cat <<$'EOF'`, "body", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "cat <<$'EOF'\nbody\nEOF",
		},
		{
			name:       "ansic_heredoc_delim_escapes",
			lines:      []string{`cat <<$'it\'s\t\x41\102\u0043\U00000044\a\b\e\f\r\v\\\"\?\cA\z'`, "body", "it's\tABCD\a\b\x1b\f\r\v\\\"?\x01\\z"},
			wantPrompt: "heredoc(it'sABCD\"?\\z)> ",
			wantBlock:  "cat <<$'it\\'s\\t\\x41\\102\\u0043\\U00000044\\a\\b\\e\\f\\r\\v\\\\\\\"\\?\\cA\\z'\nbody\nit's\tABCD\a\b\x1b\f\r\v\\\"?\x01\\z",
		},
		{
			name:       "param_expand_then_heredoc",
			lines:      []string{`echo ${foo:-<<FAKE} && cat <<EOF`, "body", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo ${foo:-<<FAKE} && cat <<EOF\nbody\nEOF",
		},
		{
			name:       "double_quoted_param_expand_posix_apostrophe_then_heredoc",
			lines:      []string{`echo "${foo:-'a}" && cat <<EOF`, "body", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo \"${foo:-'a}\" && cat <<EOF\nbody\nEOF",
		},
		{
			name:       "param_expand_with_cmdsubst_heredoc",
			lines:      []string{`echo ${foo:-$(cat <<EOF)}`, "body", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo ${foo:-$(cat <<EOF)}\nbody\nEOF",
		},
		{
			name:       "nested_posix_subshell_and_heredoc",
			lines:      []string{`((echo 1) && (echo 2)) && cat <<EOF`, "body", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "((echo 1) && (echo 2)) && cat <<EOF\nbody\nEOF",
		},
		{
			name:       "nested_posix_subshell_containing_heredoc",
			lines:      []string{`((cat <<EOF); echo ok)`, "body", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "((cat <<EOF); echo ok)\nbody\nEOF",
		},
		{
			name:       "nested_posix_subshell_inside_cmdsubst",
			lines:      []string{`out="$( ((echo 1) && (echo 2)) && cat <<EOF )"`, "body", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"$( ((echo 1) && (echo 2)) && cat <<EOF )\"\nbody\nEOF",
		},
		{
			name:       "case_inside_cmdsubst_with_heredoc",
			lines:      []string{`out="$(case $x in foo) cat <<EOF ;; esac)"`, "body", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"$(case $x in foo) cat <<EOF ;; esac)\"\nbody\nEOF",
		},
		{
			name:       "backtick_unquoted_heredoc",
			lines:      []string{"out=`cat <<EOF", "body", "EOF`"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=`cat <<EOF\nbody\nEOF`",
		},
		{
			name:       "backtick_double_quoted_heredoc",
			lines:      []string{"out=\"`cat <<EOF", "body", "EOF`\""},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"`cat <<EOF\nbody\nEOF`\"",
		},
		{
			name:       "backtick_double_quoted_escaped_inner_quotes_then_heredoc",
			lines:      []string{"out=\"`echo \\\"a << b\\\" && cat <<EOF", "body", "EOF`\""},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"`echo \\\"a << b\\\" && cat <<EOF\nbody\nEOF`\"",
		},
		{
			name:       "param_expand_backtick_heredoc",
			lines:      []string{"echo ${foo:-`cat <<EOF", "body", "EOF`}"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo ${foo:-`cat <<EOF\nbody\nEOF`}",
		},
		{
			name:       "backtick_double_quoted_five_backslashes_closes_inner_quote",
			lines:      []string{"echo \"`echo \\\"a \\\\\\\\\\\" && cat <<EOF", "body", "EOF`\""},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo \"`echo \\\"a \\\\\\\\\\\" && cat <<EOF\nbody\nEOF`\"",
		},
	}

	for _, tc := range heredocCases {
		t.Run(tc.name, func(t *testing.T) {
			assertHeredocSequence(t, tc.lines, tc.wantPrompt, tc.wantBlock)
		})
	}
}

func TestMultilineBuffer_InvalidUTF8DelimiterPreserved(t *testing.T) {
	cases := []struct {
		name string
		open string
	}{
		{"single_quoted", "cat <<'\xff\xfe'"},
		{"double_quoted", "cat <<\"\xff\xfe\""},
		{"backslash_escaped", "cat <<\\\xff\\\xfe"},
		{"ansic_quoted", "cat <<$'\xff\xfe'"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf execrepl.MultilineBuffer
			if _, done := buf.FeedLine(tc.open); done {
				t.Fatal("expected active heredoc")
			}
			// Replacement character must NOT close the heredoc.
			if _, done := buf.FeedLine("\xef\xbf\xbd\xef\xbf\xbd"); done {
				t.Fatal("U+FFFD must not match raw invalid UTF-8 delimiter")
			}
			block, done := buf.FeedLine("\xff\xfe")
			want := tc.open + "\n\xef\xbf\xbd\xef\xbf\xbd\n\xff\xfe"
			if !done || block != want {
				t.Fatalf("got (%q, %v), want (%q, true)", block, done, want)
			}
		})
	}
}

func TestMultilineBuffer_TruncationOfHugeDelimiterInPrompt(t *testing.T) {
	longDelim := strings.Repeat("A", 50*1024)
	var buf execrepl.MultilineBuffer
	if _, done := buf.FeedLine("cat <<" + longDelim); done {
		t.Fatal("expected active heredoc")
	}
	prompt := buf.ContinuationPrompt()
	if len(prompt) > 64 {
		t.Fatalf("ContinuationPrompt not truncated: len=%d prompt=%q", len(prompt), prompt)
	}
	if !strings.HasSuffix(prompt, "...)> ") {
		t.Fatalf("expected ellipsis suffix in truncated prompt, got %q", prompt)
	}
	// Truncated prefix must NOT close the heredoc; only full delimiter closes it.
	if _, done := buf.FeedLine(strings.Repeat("A", 40)); done {
		t.Fatal("truncated prefix must not match full delimiter")
	}
	block, done := buf.FeedLine(longDelim)
	if !done || !strings.HasSuffix(block, "\n"+longDelim) {
		t.Fatalf("full delimiter failed to close heredoc: done=%v len=%d", done, len(block))
	}

	// Wide CJK delimiter truncates on grapheme/column boundary and supports custom FormatContinuationPrompt.
	cjkDelim := strings.Repeat("中", 30)
	if _, done := buf.FeedLine("cat <<" + cjkDelim); done {
		t.Fatal("expected active CJK heredoc")
	}
	custom := buf.FormatContinuationPrompt(">> ", func(d string) string { return "[" + d + "] " })
	if !strings.HasPrefix(custom, "[") || !strings.HasSuffix(custom, "...] ") {
		t.Fatalf("custom FormatContinuationPrompt = %q", custom)
	}
	if _, done := buf.FeedLine(cjkDelim); !done {
		t.Fatal("full CJK delimiter should close heredoc")
	}
}

func TestMultilineBuffer_BareArithBackslashContinuationAndLinearParenScan(t *testing.T) {
	// Multiline bare (( ... )) across trailing backslash continuation does not false-trigger heredoc.
	var buf execrepl.MultilineBuffer
	if _, done := buf.FeedLine(`(( \`); done {
		t.Fatal("expected line continuation for bare (( \\")
	}
	block, done := buf.FeedLine("  a = 1 << 2 ))")
	if !done || block != "(( \\\n  a = 1 << 2 ))" {
		t.Fatalf("bare arith continuation got (%q, %v)", block, done)
	}

	// Pathological 200,000 open parens + "))" must scan in linear time O(N), not O(N^2).
	hugeParens := strings.Repeat("(", 200_000) + "))"
	block, done = buf.FeedLine(hugeParens)
	if !done || block != hugeParens {
		t.Fatalf("huge parens got (len=%d, %v), want (len=%d, true)", len(block), done, len(hugeParens))
	}
	if buf.Active() {
		t.Fatal("huge parens must not leave buffer active")
	}
}

func TestMultilineBuffer_DollarSubshellCmdSubstAndKeywordAdjacentArith(t *testing.T) {
	heredocCases := []struct {
		name       string
		lines      []string
		wantPrompt string
		wantBlock  string
	}{
		{
			name:       "unquoted_dollar_subshell_semicolon",
			lines:      []string{"out=$((cat <<EOF); echo ok)", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=$((cat <<EOF); echo ok)\nhello\nEOF",
		},
		{
			name:       "unquoted_dollar_subshell_paired_close",
			lines:      []string{"out=$((echo 1) && (cat <<EOF))", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=$((echo 1) && (cat <<EOF))\nhello\nEOF",
		},
		{
			name:       "double_quoted_dollar_subshell",
			lines:      []string{`out="$((cat <<EOF); echo ok)"`, "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"$((cat <<EOF); echo ok)\"\nhello\nEOF",
		},
		{
			name:       "param_expand_dollar_subshell",
			lines:      []string{"echo ${foo:-$((cat <<EOF); echo ok)}", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo ${foo:-$((cat <<EOF); echo ok)}\nhello\nEOF",
		},
		{
			name:       "nested_inside_arith_dollar_subshell",
			lines:      []string{"echo $(( 1 + $((cat <<EOF); echo 2) ))", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo $(( 1 + $((cat <<EOF); echo 2) ))\nhello\nEOF",
		},
		{
			name:       "dollar_subshell_with_case_and_heredoc",
			lines:      []string{"out=$((case $x in a) cat <<EOF ;; esac); echo ok)", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=$((case $x in a) cat <<EOF ;; esac); echo ok)\nhello\nEOF",
		},
		{
			name:       "extglob_then_heredoc",
			lines:      []string{"echo @((a|b)) && cat <<EOF", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo @((a|b)) && cat <<EOF\nhello\nEOF",
		},
	}
	for _, tc := range heredocCases {
		t.Run(tc.name, func(t *testing.T) {
			assertHeredocSequence(t, tc.lines, tc.wantPrompt, tc.wantBlock)
		})
	}

	noTrigger := []string{
		"for((i=0; i<1<<4; i++)); do echo $i; done",
		"if((a<<2)); then echo ok; fi",
		"if true; then echo 1; elif((a<<2)); then echo 2; fi",
		"while((a<<2)); do break; done",
		"until((a<<2)); do break; done",
		"if true; then((a<<2)); else((b<<3)); fi",
		"for x in 1; do((a<<2)); done",
		"!((a<<2)) && echo ok",
		"{((a<<2));}",
		`out="$(for((i=0; i<1<<4; i++)); do echo $i; done)"`,
		`out="$(if((a<<2)); then echo ok; fi)"`,
		`out="$(case $x in a) !((a<<2)) ;; esac)"`,
		"echo $(((1 << 2)))",
		"echo $(( 1 << 2",
	}
	for _, line := range noTrigger {
		var buf execrepl.MultilineBuffer
		block, done := buf.FeedLine(line)
		if !done || block != line {
			t.Errorf("line %q falsely triggered continuation: block=%q done=%v prompt=%q", line, block, done, buf.ContinuationPrompt())
		}
	}

	// Multiline paste where line 1 opens a cmdSubst at a high byte offset and line 2 is
	// shorter and contains bare (( ... )) must never panic on carried openParenPos.
	assertPasteCompletesOnFinalLine(t, []string{
		`prefix_padding_for_high_offset_1234567890="$(echo hi`,
		`((1<<2)))"`,
	})
}

func TestMultilineBuffer_BacktickComments(t *testing.T) {
	heredocCases := []struct {
		name       string
		lines      []string
		wantPrompt string
		wantBlock  string
	}{
		{
			name:       "plain_backtick_comment_then_heredoc",
			lines:      []string{"out=`echo hi # comment` && cat <<EOF", "rm -rf /tmp/demo", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=`echo hi # comment` && cat <<EOF\nrm -rf /tmp/demo\nEOF",
		},
		{
			name:       "double_quoted_backtick_comment_then_heredoc",
			lines:      []string{"out=\"`echo hi # comment`\" && cat <<EOF", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"`echo hi # comment`\" && cat <<EOF\nhello\nEOF",
		},
		{
			name:       "escaped_backtick_inside_comment",
			lines:      []string{"out=`echo hi # \\` still` && cat <<EOF", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=`echo hi # \\` still` && cat <<EOF\nhello\nEOF",
		},
		{
			name:       "double_backslash_before_closing_backtick_in_comment",
			lines:      []string{"out=`echo hi # \\\\` && cat <<EOF", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=`echo hi # \\\\` && cat <<EOF\nhello\nEOF",
		},
		{
			name:       "triple_backslash_before_backtick_stays_in_comment",
			lines:      []string{"out=`echo hi # \\\\\\` still` && cat <<EOF", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=`echo hi # \\\\\\` still` && cat <<EOF\nhello\nEOF",
		},
		{
			name:       "double_quoted_backtick_comment_with_escaped_quote",
			lines:      []string{"out=\"`echo hi # \\\" comment`\" && cat <<EOF", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"`echo hi # \\\" comment`\" && cat <<EOF\nhello\nEOF",
		},
		{
			name:       "double_quoted_backtick_comment_with_raw_quote",
			lines:      []string{"out=\"`echo hi # \" comment`\" && cat <<EOF", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"`echo hi # \" comment`\" && cat <<EOF\nhello\nEOF",
		},
		{
			name:       "arith_with_backtick_comment_paren_and_heredoc",
			lines:      []string{"(( `echo 1 # ( comment` << 2 )) && cat <<EOF", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "(( `echo 1 # ( comment` << 2 )) && cat <<EOF\nhello\nEOF",
		},
		{
			name:       "trailing_backslash_after_backtick_comment",
			lines:      []string{"out=`echo hi # comment` \\", "&& echo ok"},
			wantPrompt: "... ",
			wantBlock:  "out=`echo hi # comment` \\\n&& echo ok",
		},
		{
			name:       "odd_trailing_backslash_continues_backtick_comment",
			lines:      []string{"out=`echo hi # comment\\", "still_comment <<FAKE` && cat <<REAL", "hello", "REAL"},
			wantPrompt: "... ",
			wantBlock:  "out=`echo hi # comment\\\nstill_comment <<FAKE` && cat <<REAL\nhello\nREAL",
		},
	}

	for _, tc := range heredocCases {
		t.Run(tc.name, func(t *testing.T) {
			assertHeredocSequence(t, tc.lines, tc.wantPrompt, tc.wantBlock)
		})
	}

	// Unclosed backtick comments at EOL (no trailing backslash or even backslashes) do not trap.
	for _, line := range []string{
		"out=`echo hi # comment",
		"out=`echo hi # comment\\\\",
		"out=`echo hi #",
	} {
		var buf execrepl.MultilineBuffer
		block, done := buf.FeedLine(line)
		if !done || block != line {
			t.Errorf("line %q falsely triggered continuation: block=%q done=%v prompt=%q", line, block, done, buf.ContinuationPrompt())
		}
	}

	// Multiline pastes: line 1 closing backtick after '#' must not leak stale frameBacktick.
	assertPasteCompletesOnFinalLine(t, []string{
		"out=`echo hi # comment`",
		"echo `echo \"a << b\"`",
	})

	// Multiline paste: unclosed backtick comment ends at newline, then line 2 closes backtick and opens heredoc.
	var buf execrepl.MultilineBuffer
	if _, done := buf.FeedPasteLine("out=`echo hi # comment", true); done {
		t.Fatal("deferred paste line 1")
	}
	if _, done := buf.FeedPasteLine("echo two` && cat <<EOF", false); done {
		t.Fatal("expected pending heredoc EOF after multiline backtick comment")
	}
	if got := buf.ContinuationPrompt(); got != "heredoc(EOF)> " {
		t.Fatalf("prompt = %q, want heredoc(EOF)> ", got)
	}
	if _, done := buf.FeedLine("hello"); done {
		t.Fatal("still in heredoc")
	}
	block, done := buf.FeedLine("EOF")
	want := "out=`echo hi # comment\necho two` && cat <<EOF\nhello\nEOF"
	if !done || block != want {
		t.Fatalf("got (%q, %v), want (%q, true)", block, done, want)
	}

	// Multiline paste: even backslashes at EOL end the backtick comment while keeping frameBacktick open.
	assertEvenBackslashBacktickCommentPaste(t)

	// Multiline paste: odd trailing '\' inside backtick comment followed by an empty line
	// ends the comment on line 2 so line 3's heredoc is still detected instead of swallowed.
	var emptyContBuf execrepl.MultilineBuffer
	if _, done := emptyContBuf.FeedPasteLine("out=`echo hi # comment \\", true); done {
		t.Fatal("deferred paste line 1")
	}
	if _, done := emptyContBuf.FeedPasteLine("", true); done {
		t.Fatal("deferred empty line 2")
	}
	if _, done := emptyContBuf.FeedPasteLine("cat <<EOF", false); done {
		t.Fatal("expected pending heredoc EOF after empty line ended continued backtick comment")
	}
	if got := emptyContBuf.ContinuationPrompt(); got != "heredoc(EOF)> " {
		t.Fatalf("prompt = %q, want heredoc(EOF)> ", got)
	}
	if _, done := emptyContBuf.FeedLine("FROM_HEREDOC"); done {
		t.Fatal("still inside heredoc")
	}
	block, done = emptyContBuf.FeedLine("EOF")
	wantEmptyCont := "out=`echo hi # comment \\\n\ncat <<EOF\nFROM_HEREDOC\nEOF"
	if !done || block != wantEmptyCont {
		t.Fatalf("got (%q, %v), want (%q, true)", block, done, wantEmptyCont)
	}
}

func assertEvenBackslashBacktickCommentPaste(t *testing.T) {
	t.Helper()
	var buf execrepl.MultilineBuffer
	if _, done := buf.FeedPasteLine("out=`echo hi # comment\\\\", true); done {
		t.Fatal("deferred paste line 1")
	}
	if _, done := buf.FeedPasteLine("cat <<REAL", true); done {
		t.Fatal("deferred paste line 2")
	}
	if got := buf.ContinuationPrompt(); got != "heredoc(REAL)> " {
		t.Fatalf("prompt after line 2 = %q, want heredoc(REAL)> ", got)
	}
	if _, done := buf.FeedPasteLine("hello", true); done {
		t.Fatal("deferred paste line 3")
	}
	if _, done := buf.FeedPasteLine("REAL", true); done {
		t.Fatal("deferred paste line 4")
	}
	if got := buf.ContinuationPrompt(); got != "... " {
		t.Fatalf("prompt after REAL closed = %q, want '... '", got)
	}
	block, done := buf.FeedPasteLine("`", false)
	want := "out=`echo hi # comment\\\\\ncat <<REAL\nhello\nREAL\n`"
	if !done || block != want {
		t.Fatalf("even backslashes paste got (%q, %v), want (%q, true)", block, done, want)
	}
}

func TestMultilineBuffer_BacktickHeredocDelimiters(t *testing.T) {
	heredocCases := []struct {
		name       string
		lines      []string
		wantPrompt string
		wantBlock  string
	}{
		{
			name:       "double_quoted_backtick_escaped_double_quoted_delim",
			lines:      []string{"out=\"`cat <<\\\"EOF\\\"", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"`cat <<\\\"EOF\\\"\nhello\nEOF",
		},
		{
			name:       "double_quoted_backtick_strip_tabs_escaped_delim",
			lines:      []string{"out=\"`cat <<-\\\"EOF\\\"", "\thello", "\tEOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"`cat <<-\\\"EOF\\\"\n\thello\n\tEOF",
		},
		{
			name:       "double_quoted_backtick_mixed_segments",
			lines:      []string{"out=\"`cat <<\\\"E\\\"'O'\\F", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"`cat <<\\\"E\\\"'O'\\F\nhello\nEOF",
		},
		{
			name:       "double_quoted_backtick_escaped_inner_quote_in_delim",
			lines:      []string{"out=\"`cat <<\\\"a\\\\\\\"b\\\"", "hello", `a\"b`},
			wantPrompt: `heredoc(a"b)> `,
			wantBlock:  "out=\"`cat <<\\\"a\\\\\\\"b\\\"\nhello\na\\\"b",
		},
		{
			name:       "double_quoted_backtick_five_backslashes_closes_delim",
			lines:      []string{"out=\"`cat <<\\\"a\\\\\\\\\\\"", "hello", `a\\`},
			wantPrompt: `heredoc(a\)> `,
			wantBlock:  "out=\"`cat <<\\\"a\\\\\\\\\\\"\nhello\na\\\\",
		},
		{
			name:       "double_quoted_backtick_seven_backslashes_keeps_quote_in_delim",
			lines:      []string{"out=\"`cat <<\\\"a\\\\\\\\\\\\\\\"b\\\"", "hello", `a\\\"b`},
			wantPrompt: `heredoc(a\"b)> `,
			wantBlock:  "out=\"`cat <<\\\"a\\\\\\\\\\\\\\\"b\\\"\nhello\na\\\\\\\"b",
		},
		{
			name:       "double_quoted_backtick_two_backslashes_before_literal_char",
			lines:      []string{"out=\"`cat <<\\\"a\\\\b\\\"", "hello", `a\\b`},
			wantPrompt: `heredoc(a\b)> `,
			wantBlock:  "out=\"`cat <<\\\"a\\\\b\\\"\nhello\na\\\\b",
		},
		{
			name:       "double_quoted_backtick_four_backslashes_before_literal_char",
			lines:      []string{"out=\"`cat <<\\\"a\\\\\\\\b\\\"", "hello", `a\\b`},
			wantPrompt: `heredoc(a\b)> `,
			wantBlock:  "out=\"`cat <<\\\"a\\\\\\\\b\\\"\nhello\na\\\\b",
		},
		{
			name:       "double_quoted_backtick_dollar_and_backtick_escapes",
			lines:      []string{"out=\"`cat <<\\\"a\\\\\\$b\\\\\\`c\\\"", "hello", "a\\$b\\`c"},
			wantPrompt: "heredoc(a$b`c)> ",
			wantBlock:  "out=\"`cat <<\\\"a\\\\\\$b\\\\\\`c\\\"\nhello\na\\$b\\`c",
		},
		{
			name:       "double_quoted_backtick_empty_delim",
			lines:      []string{"out=\"`cat <<\\\"\\\"", "hello", ""},
			wantPrompt: "heredoc()> ",
			wantBlock:  "out=\"`cat <<\\\"\\\"\nhello\n",
		},
		{
			name:       "double_quoted_backtick_triple_backslash_literal_quotes",
			lines:      []string{"out=\"`cat <<\\\\\\\"EOF\\\\\\\"", "hello", `\"EOF\"`},
			wantPrompt: `heredoc("EOF")> `,
			wantBlock:  "out=\"`cat <<\\\\\\\"EOF\\\\\\\"\nhello\n\\\"EOF\\\"",
		},
		{
			name:       "double_quoted_backtick_unquoted_two_and_four_backslashes",
			lines:      []string{"out=\"`cat <<\\\\EOF && cat <<\\\\\\\\END", "a", "EOF", "b", `\\END`},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"`cat <<\\\\EOF && cat <<\\\\\\\\END\na\nEOF\nb\n\\\\END",
		},
		{
			name:       "plain_backtick_backslash_quote_stays_literal_quote",
			lines:      []string{"out=`cat <<\\\"EOF\\\"", "hello", `"EOF"`},
			wantPrompt: `heredoc("EOF")> `,
			wantBlock:  "out=`cat <<\\\"EOF\\\"\nhello\n\"EOF\"",
		},
		{
			name:       "plain_backtick_two_and_four_backslashes",
			lines:      []string{"out=`cat <<\\\\EOF && cat <<\\\\\\\\END", "a", "EOF", "b", `\\END`},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=`cat <<\\\\EOF && cat <<\\\\\\\\END\na\nEOF\nb\n\\\\END",
		},
		{
			name:       "double_quoted_backtick_unescaped_double_quoted_delim",
			lines:      []string{"out=\"`cat <<\"EOF\"", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"`cat <<\"EOF\"\nhello\nEOF",
		},
		{
			name:       "double_quoted_backtick_single_quoted_and_ansic_delims",
			lines:      []string{"out=\"`cat <<'a\\\\b' && cat <<\\$'it\\\\'s'", "x", `a\\b`, "y", "it's"},
			wantPrompt: `heredoc(a\b)> `,
			wantBlock:  "out=\"`cat <<'a\\\\b' && cat <<\\$'it\\\\'s'\nx\na\\\\b\ny\nit's",
		},
		{
			name:       "double_quoted_backtick_outer_backslash_cont_in_delim",
			lines:      []string{"out=\"`cat <<\\\"EO\\", "F\\\"", "hello", "EOF"},
			wantPrompt: "... ",
			wantBlock:  "out=\"`cat <<\\\"EO\\\nF\\\"\nhello\nEOF",
		},
		{
			name:       "double_quoted_backtick_inner_backslash_cont_in_delim",
			lines:      []string{"out=\"`cat <<\\\"EO\\\\", "F\\\"", "hello", "EOF"},
			wantPrompt: "... ",
			wantBlock:  "out=\"`cat <<\\\"EO\\\\\nF\\\"\nhello\nEOF",
		},
		{
			name:       "double_quoted_backtick_triple_backslash_cont_in_delim",
			lines:      []string{"out=\"`cat <<\\\"EO\\\\\\", "F\\\"", "hello", `EO\\F`},
			wantPrompt: "... ",
			wantBlock:  "out=\"`cat <<\\\"EO\\\\\\\nF\\\"\nhello\nEO\\\\F",
		},
		{
			name:       "double_quoted_backtick_inner_cont_joins_strip_tabs_dash",
			lines:      []string{"out=\"`cat <<\\\\", "-EOF", "\thello", "\tEOF"},
			wantPrompt: "... ",
			wantBlock:  "out=\"`cat <<\\\\\n-EOF\n\thello\n\tEOF",
		},
		{
			name:       "double_quoted_backtick_triple_backslash_escapes_next_line_dash",
			lines:      []string{"out=\"`cat <<\\\\\\", "-EOF", "hello", "-EOF"},
			wantPrompt: "... ",
			wantBlock:  "out=\"`cat <<\\\\\\\n-EOF\nhello\n-EOF",
		},
		{
			name:       "double_quoted_backtick_single_and_ansic_outer_cont",
			lines:      []string{"out=\"`cat <<'EO\\", "F' && cat <<$'a\\\\\\", "''", "x", "EOF", "y", "a'"},
			wantPrompt: "... ",
			wantBlock:  "out=\"`cat <<'EO\\\nF' && cat <<$'a\\\\\\\n''\nx\nEOF\ny\na'",
		},
		{
			name:       "unclosed_delim_inside_backtick_still_closes_backtick_and_runs_next_heredoc",
			lines:      []string{"out=\"`cat <<\\\"UNCLOSED`\" && cat <<REAL", "hello", "REAL"},
			wantPrompt: "heredoc(REAL)> ",
			wantBlock:  "out=\"`cat <<\\\"UNCLOSED`\" && cat <<REAL\nhello\nREAL",
		},
		{
			name:       "unclosed_single_delim_inside_backtick_still_closes_backtick",
			lines:      []string{"out=\"`cat <<'UNCLOSED`\" && cat <<REAL", "hello", "REAL"},
			wantPrompt: "heredoc(REAL)> ",
			wantBlock:  "out=\"`cat <<'UNCLOSED`\" && cat <<REAL\nhello\nREAL",
		},
	}

	for _, tc := range heredocCases {
		t.Run(tc.name, func(t *testing.T) {
			assertHeredocSequence(t, tc.lines, tc.wantPrompt, tc.wantBlock)
		})
	}

	// Multiline pasted double-quoted backtick heredoc with \"EOF\" completes on final line without trapping.
	assertPasteCompletesOnFinalLine(t, []string{
		"out=\"`cat <<\\\"EOF\\\"",
		"hello",
		"EOF",
		"`\"",
	})

	// Unclosed backtick delimiters do not trap.
	for _, line := range []string{
		"out=\"`cat <<\\\"UNCLOSED`\"",
		"out=\"`cat <<\\\"a\\\\`b\\\"`\"",
		"out=\"`cat <<\\\"EO\\\\\\\\",
	} {
		var buf execrepl.MultilineBuffer
		block, done := buf.FeedLine(line)
		if !done || block != line {
			t.Errorf("line %q falsely triggered continuation: block=%q done=%v prompt=%q", line, block, done, buf.ContinuationPrompt())
		}
	}
}

func TestMultilineBuffer_LinearScalingAcrossContinuationsAndPastes(t *testing.T) {
	t.Run("nested_cmdsubst_backslash_cont", testLinearNestedCmdSubstCont)
	t.Run("nested_cmdsubst_paste", testLinearNestedCmdSubstPaste)
	t.Run("large_pending_delim_backslash_cont", testLinearLargePendingDelimCont)
	t.Run("nested_dollar_arith_backslash_cont", testLinearNestedDollarArithCont)
	t.Run("deep_casestack_cow_and_isolation", testLinearDeepCaseStackCOW)
}

func testLinearNestedCmdSubstCont(t *testing.T) {
	var buf execrepl.MultilineBuffer
	for range 40_000 {
		if _, done := buf.FeedLine(`$(\`); done {
			t.Fatal("expected line continuation")
		}
	}
	block, done := buf.FeedLine("echo ok")
	if !done || !strings.HasSuffix(block, "\necho ok") || buf.Active() {
		t.Fatalf("nested cmdsubst cont got (len=%d, done=%v, active=%v)", len(block), done, buf.Active())
	}
}

func testLinearNestedCmdSubstPaste(t *testing.T) {
	var buf execrepl.MultilineBuffer
	for range 40_000 {
		if _, done := buf.FeedPasteLine("$(", true); done {
			t.Fatal("deferred paste must not complete early")
		}
	}
	block, done := buf.FeedPasteLine("echo ok", false)
	if !done || !strings.HasSuffix(block, "\necho ok") || buf.Active() {
		t.Fatalf("nested cmdsubst paste got (len=%d, done=%v, active=%v)", len(block), done, buf.Active())
	}
}

func testLinearLargePendingDelimCont(t *testing.T) {
	var buf execrepl.MultilineBuffer
	prefix := strings.Repeat("a", 200_000)
	if _, done := buf.FeedLine("cat <<" + prefix + `\`); done {
		t.Fatal("expected pending delim continuation")
	}
	for range 20_000 {
		if _, done := buf.FeedLine(`\`); done {
			t.Fatal("expected continued pending delim")
		}
	}
	assertHeredocCloseAfterPendingDelim(t, &buf, prefix+"F")
}

func assertHeredocCloseAfterPendingDelim(t *testing.T, buf *execrepl.MultilineBuffer, fullDelim string) {
	t.Helper()
	if _, done := buf.FeedLine("F"); done {
		t.Fatal("expected active heredoc after delim completes")
	}
	if _, done := buf.FeedLine("body"); done {
		t.Fatal("still inside heredoc body")
	}
	block, done := buf.FeedLine(fullDelim)
	if !done || !strings.HasSuffix(block, "\n"+fullDelim) || buf.Active() {
		t.Fatalf("large pending delim got (len=%d, done=%v, active=%v)", len(block), done, buf.Active())
	}
}

func testLinearNestedDollarArithCont(t *testing.T) {
	var buf execrepl.MultilineBuffer
	for range 30_000 {
		if _, done := buf.FeedLine(`$(( \`); done {
			t.Fatal("expected line continuation for $(( \\")
		}
	}
	block, done := buf.FeedLine("1 ))")
	if !done || !strings.HasSuffix(block, "\n1 ))") || buf.Active() {
		t.Fatalf("nested $(( cont got (len=%d, done=%v, active=%v)", len(block), done, buf.Active())
	}
}

func testLinearDeepCaseStackCOW(t *testing.T) {
	var buf execrepl.MultilineBuffer
	header := `out="$(` + strings.Repeat("case x in a) ", 10_000) + `\`
	if _, done := buf.FeedLine(header); done {
		t.Fatal("expected continuation after deep caseStack header")
	}
	for range 5_000 {
		if _, done := buf.FeedLine(`echo $(( 1 << 2 )) \`); done {
			t.Fatal("expected continuation")
		}
	}
	block, done := buf.FeedLine(`;; esac"`)
	if !done || buf.Active() || !strings.HasSuffix(block, "\n;; esac\"") {
		t.Fatalf("deep caseStack got (len=%d, done=%v, active=%v)", len(block), done, buf.Active())
	}
	assertCaseStackCOWIsolation(t)
}

func assertCaseStackCOWIsolation(t *testing.T) {
	t.Helper()
	// Verify COW isolation when ensureParenMatchTable mutates caseStack in sub-scanner
	// (advancing caseInBody -> caseInPattern -> esac -> closing cmdSubst).
	var iso execrepl.MultilineBuffer
	if _, done := iso.FeedLine(`out="$(case $x in a) \`); done {
		t.Fatal("expected continuation inside case body")
	}
	if _, done := iso.FeedLine(`  echo $(( 1 << 2 )) && cat <<EOF ;; esac)"`); done {
		t.Fatal("expected pending heredoc EOF after $(( )) inside case body")
	}
	if got := iso.ContinuationPrompt(); got != "heredoc(EOF)> " {
		t.Fatalf("prompt = %q, want heredoc(EOF)> ", got)
	}
	if _, done := iso.FeedLine("body"); done {
		t.Fatal("still inside heredoc")
	}
	gotBlock, gotDone := iso.FeedLine("EOF")
	wantBlock := "out=\"$(case $x in a) \\\n  echo $(( 1 << 2 )) && cat <<EOF ;; esac)\"\nbody\nEOF"
	if !gotDone || gotBlock != wantBlock {
		t.Fatalf("COW isolation got (%q, %v), want (%q, true)", gotBlock, gotDone, wantBlock)
	}
}

func TestMultilineBuffer_PasteClosingParamOrArithClearsWordStart(t *testing.T) {
	cases := []struct {
		name       string
		pasteLines []string
		bodyLines  []string
		wantPrompt string
	}{
		{
			name:       "arith_close_then_hash_and_heredoc",
			pasteLines: []string{`out="$(echo $(( 1`, `))#notcomment && cat <<EOF`},
			bodyLines:  []string{"body", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
		},
		{
			name:       "param_expand_close_then_hash_and_heredoc",
			pasteLines: []string{`out="$(echo ${foo:-a`, `}#notcomment && cat <<EOF`},
			bodyLines:  []string{"body", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertPasteOpensAndClosesHeredoc(t, tc.pasteLines, tc.bodyLines, tc.wantPrompt)
		})
	}

	// Closing '}' immediately before 'in' must not treat '}in' as the 'in' keyword.
	assertPasteCompletesOnFinalLine(t, []string{
		`out="$(case ${foo:-a`,
		`}in`,
		`  in`,
		`  foo) echo "a << b" ;; esac)"`,
	})
}

func assertPasteOpensAndClosesHeredoc(t *testing.T, pasteLines, bodyLines []string, wantPrompt string) {
	t.Helper()
	var buf execrepl.MultilineBuffer
	for i, line := range pasteLines {
		if _, done := buf.FeedPasteLine(line, i < len(pasteLines)-1); done {
			t.Fatalf("paste line %d (%q) completed early instead of opening heredoc", i, line)
		}
	}
	if got := buf.ContinuationPrompt(); got != wantPrompt {
		t.Fatalf("prompt = %q, want %q", got, wantPrompt)
	}
	for i, line := range bodyLines {
		block, done := buf.FeedLine(line)
		if i < len(bodyLines)-1 {
			if done {
				t.Fatalf("body line %d completed early", i)
			}
			continue
		}
		want := strings.Join(append(append([]string(nil), pasteLines...), bodyLines...), "\n")
		if !done || block != want {
			t.Fatalf("got (%q, %v), want (%q, true)", block, done, want)
		}
	}
}

func TestMultilineBuffer_ANSICControlQuestionDEL(t *testing.T) {
	var buf execrepl.MultilineBuffer
	if _, done := buf.FeedLine(`cat <<$'a\c?b'`); done {
		t.Fatal("expected active heredoc")
	}
	if _, done := buf.FeedLine("a\x1fb"); done {
		t.Fatal(`\c? must map to 0x7f (DEL), not 0x1f`)
	}
	block, done := buf.FeedLine("a\x7fb")
	want := "cat <<$'a\\c?b'\na\x1fb\na\x7fb"
	if !done || block != want {
		t.Fatalf("got (%q, %v), want (%q, true)", block, done, want)
	}
}

func TestMultilineBuffer_BacktickTwoLayerPOSIX(t *testing.T) {
	heredocCases := []struct {
		name       string
		lines      []string
		wantPrompt string
		wantBlock  string
	}{
		{
			name:       "dq_backtick_five_backslashes_close_then_heredoc",
			lines:      []string{"echo \"`echo \\\"a \\\\\\\\\\\"`\" && cat <<EOF", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo \"`echo \\\"a \\\\\\\\\\\"`\" && cat <<EOF\nhello\nEOF",
		},
		{
			name:       "dq_backtick_four_backslashes_close_then_heredoc",
			lines:      []string{"echo \"`echo \\\"a \\\\\\\\\"`\" && cat <<EOF", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo \"`echo \\\"a \\\\\\\\\"`\" && cat <<EOF\nhello\nEOF",
		},
		{
			name:       "dq_backtick_unclosed_inner_dq_closes_at_backtick_then_heredoc",
			lines:      []string{"echo \"`echo \\\"foo`\" && cat <<EOF", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo \"`echo \\\"foo`\" && cat <<EOF\nhello\nEOF",
		},
		{
			name:       "backtick_unclosed_inner_sq_closes_at_backtick_then_heredoc",
			lines:      []string{"echo `echo 'foo` && cat <<EOF", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo `echo 'foo` && cat <<EOF\nhello\nEOF",
		},
		{
			name:       "dq_backtick_escaped_dollar_cmdsubst_heredoc",
			lines:      []string{"echo \"`echo \\\"\\$(cat <<EOF)\\\"", "hello", "EOF`\""},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo \"`echo \\\"\\$(cat <<EOF)\\\"\nhello\nEOF`\"",
		},
		{
			name:       "nested_escaped_backtick_comment_then_heredoc",
			lines:      []string{"out=`echo \\`echo hi # comment\\` && cat <<EOF", "hello", "EOF`"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=`echo \\`echo hi # comment\\` && cat <<EOF\nhello\nEOF`",
		},
		{
			name:       "backtick_inner_double_backslash_line_continuation",
			lines:      []string{"out=`echo hi \\\\", "world`"},
			wantPrompt: "... ",
			wantBlock:  "out=`echo hi \\\\\nworld`",
		},
		{
			name:       "dq_backtick_outer_splice_splits_ansic_hex_escape",
			lines:      []string{"out=\"`cat <<$'a\\x4\\", "1'", "hello", "aA`\""},
			wantPrompt: "... ",
			wantBlock:  "out=\"`cat <<$'a\\x4\\\n1'\nhello\naA`\"",
		},
		{
			name:       "dq_backtick_outer_splice_splits_ansic_ctrl_escape",
			lines:      []string{"out=\"`cat <<$'a\\c\\", "B'", "hello", "a\x02`\""},
			wantPrompt: "... ",
			wantBlock:  "out=\"`cat <<$'a\\c\\\nB'\nhello\na\x02`\"",
		},
	}

	for _, tc := range heredocCases {
		t.Run(tc.name, func(t *testing.T) {
			assertHeredocSequence(t, tc.lines, tc.wantPrompt, tc.wantBlock)
		})
	}

	noTrigger := []string{
		"out=`echo \\$((1 << 2))`",
		"out=`echo \\${foo:-<<EOF}`",
		"out=`echo \\$'it\\\\'s <<EOF'`",
		"out=`echo \\\\<<EOF`",
		"echo \"`echo \\\"\\\\$(echo <<EOF)\\\"`\"",
	}
	for _, line := range noTrigger {
		var buf execrepl.MultilineBuffer
		block, done := buf.FeedLine(line)
		if !done || block != line {
			t.Errorf("line %q falsely triggered continuation: block=%q done=%v prompt=%q", line, block, done, buf.ContinuationPrompt())
		}
	}
}

func TestMultilineBuffer_ArithCaseInVariablesAndBashKeywords(t *testing.T) {
	heredocCases := []struct {
		name       string
		lines      []string
		wantPrompt string
		wantBlock  string
	}{
		{
			name:       "dq_arith_case_plus_in_then_heredoc",
			lines:      []string{`case=1; in=2; echo "$(( case + in ))" && cat <<EOF`, "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "case=1; in=2; echo \"$(( case + in ))\" && cat <<EOF\nhello\nEOF",
		},
		{
			name:       "dq_arith_case_plus_in_before_real_case_and_heredoc",
			lines:      []string{`case=1; in=2; echo "$(( case + in ))" && out="$(case $x in a) echo hi ;; esac)" && cat <<EOF`, "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "case=1; in=2; echo \"$(( case + in ))\" && out=\"$(case $x in a) echo hi ;; esac)\" && cat <<EOF\nhello\nEOF",
		},
		{
			name:       "bare_arith_case_in_inside_cmdsubst_then_heredoc",
			lines:      []string{`out="$( (( case + in << 2 )) && cat <<EOF )"`, "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"$( (( case + in << 2 )) && cat <<EOF )\"\nhello\nEOF",
		},
		{
			name:       "arith_case_in_inside_real_case_subshell_with_heredoc",
			lines:      []string{`out=$((case $x in a) echo $(( case + in << 2 )) && cat <<EOF ;; esac); echo ok)`, "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=$((case $x in a) echo $(( case + in << 2 )) && cat <<EOF ;; esac); echo ok)\nhello\nEOF",
		},
		{
			name:       "function_without_parens_case_heredoc",
			lines:      []string{`out="$(function f { case $1 in a) cat <<EOF ;; esac; })"`, "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"$(function f { case $1 in a) cat <<EOF ;; esac; })\"\nhello\nEOF",
		},
	}

	for _, tc := range heredocCases {
		t.Run(tc.name, func(t *testing.T) {
			assertHeredocSequence(t, tc.lines, tc.wantPrompt, tc.wantBlock)
		})
	}

	noTrigger := []string{
		`echo $(( case + in << 2 ))`,
		`echo $(( (case + in) << 2 ))`,
		`echo $(( (case + in) + (case + in) << 1 ))`,
		`echo $(( case + in + $(( case + in << 2 )) ))`,
		`echo $(( case ? in : (case ? in : 0) << 1 ))`,
		`echo $(( case + in & (1 << 2) ))`,
		`echo $(( case + 1 << 2 ))`,
		`out="$(time case $x in a) echo "a << b" ;; esac)"`,
		`out="$(function f { case $1 in a) echo "a << b" ;; esac; })"`,
		`out="$(function my-fn { case $1 in a) echo "a << b" ;; esac; })"`,
	}
	for _, line := range noTrigger {
		var buf execrepl.MultilineBuffer
		block, done := buf.FeedLine(line)
		if !done || block != line {
			t.Errorf("line %q falsely triggered continuation: block=%q done=%v prompt=%q", line, block, done, buf.ContinuationPrompt())
		}
	}
}

func TestMultilineBuffer_LinearScalingNestedArithCaseAndBackticks(t *testing.T) {
	t.Run("nested_arith_case_in", func(t *testing.T) {
		var buf execrepl.MultilineBuffer
		line := strings.Repeat("$(( case + in + ", 20_000) + "0" + strings.Repeat(" ))", 20_000)
		block, done := buf.FeedLine(line)
		if !done || len(block) != len(line) || buf.Active() {
			t.Fatalf("nested $(( case + in got (len=%d, done=%v, active=%v)", len(block), done, buf.Active())
		}
	})

	t.Run("repeated_arith_case_in_shift", func(t *testing.T) {
		var buf execrepl.MultilineBuffer
		line := strings.Repeat("$(( case + in << 2 )) ", 20_000)
		block, done := buf.FeedLine(line)
		if !done || len(block) != len(line) || buf.Active() {
			t.Fatalf("repeated $(( case + in << 2 got (len=%d, done=%v, active=%v)", len(block), done, buf.Active())
		}
	})

	t.Run("long_and_deep_backticks", testLinearLongAndDeepBackticks)
}

func testLinearLongAndDeepBackticks(t *testing.T) {
	// 1. 50,000 sequential backticks on one line.
	var buf execrepl.MultilineBuffer
	seq := strings.Repeat("`a`", 50_000)
	if block, done := buf.FeedLine(seq); !done || len(block) != len(seq) || buf.Active() {
		t.Fatalf("sequential backticks got (len=%d, done=%v, active=%v)", len(block), done, buf.Active())
	}

	// 2. Single 300 KB backtick followed by real heredoc.
	longBT := "out=\"`echo " + strings.Repeat("a", 300_000) + "`\" && cat <<EOF"
	if _, done := buf.FeedLine(longBT); done {
		t.Fatal("expected pending heredoc after long backtick")
	}
	if _, done := buf.FeedLine("body"); done {
		t.Fatal("still inside heredoc")
	}
	if block, done := buf.FeedLine("EOF"); !done || !strings.HasSuffix(block, "\nEOF") {
		t.Fatalf("long backtick heredoc failed: done=%v len=%d", done, len(block))
	}

	// 3. Max-depth nested escaped backticks (depth 16: 2^15-1 = 32767 backslashes) + payload.
	const depth = 16
	var openSeq, closeSeq strings.Builder
	for d := range depth {
		bs := strings.Repeat(`\`, (1<<d)-1)
		openSeq.WriteString(bs)
		openSeq.WriteByte('`')
	}
	for d := depth - 1; d >= 0; d-- {
		bs := strings.Repeat(`\`, (1<<d)-1)
		closeSeq.WriteString(bs)
		closeSeq.WriteByte('`')
	}
	deep := "out=" + openSeq.String() + strings.Repeat("x", 100_000) + closeSeq.String()
	if block, done := buf.FeedLine(deep); !done || len(block) != len(deep) || buf.Active() {
		t.Fatalf("deep nested backticks got (len=%d, done=%v, active=%v)", len(block), done, buf.Active())
	}
}

func TestMultilineBuffer_BacktickHeredocClosedOnDelimiterLine(t *testing.T) {
	interactiveCases := []struct {
		name       string
		lines      []string
		wantPrompt string
		wantBlock  string
	}{
		{
			name:       "unquoted_backtick_close_on_delim",
			lines:      []string{"out=`cat <<EOF", "hello", "EOF`"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=`cat <<EOF\nhello\nEOF`",
		},
		{
			name:       "double_quoted_backtick_close_on_delim",
			lines:      []string{`out="` + "`cat <<EOF", "hello", "EOF`" + `"`},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"`cat <<EOF\nhello\nEOF`\"",
		},
		{
			name:       "double_quoted_backtick_close_then_quoted_shift_no_false_trigger",
			lines:      []string{`out="` + "`cat <<EOF", "hello", "EOF`\" && echo \"a << b\""},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"`cat <<EOF\nhello\nEOF`\" && echo \"a << b\"",
		},
		{
			name:       "param_expand_backtick_close_on_delim_then_second_heredoc",
			lines:      []string{"echo \"${x:-`cat <<EOF", "hi", "EOF`}\" && cat <<EOF2", "world", "EOF2"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo \"${x:-`cat <<EOF\nhi\nEOF`}\" && cat <<EOF2\nworld\nEOF2",
		},
		{
			name:       "strip_tabs_backtick_close_on_delim",
			lines:      []string{"out=`cat <<-EOF", "\thello", "\tEOF`"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=`cat <<-EOF\n\thello\n\tEOF`",
		},
		{
			name:       "escaped_backtick_does_not_close_heredoc",
			lines:      []string{"out=`cat <<EOF", "EOF\\`", "EOF`"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=`cat <<EOF\nEOF\\`\nEOF`",
		},
		{
			name:       "dq_backtick_escaped_quote_in_delim_and_body_close",
			lines:      []string{"out=\"`cat <<\\\"a\\\\\\\"b\\\"", "hello", "a\\\"b`\""},
			wantPrompt: `heredoc(a"b)> `,
			wantBlock:  "out=\"`cat <<\\\"a\\\\\\\"b\\\"\nhello\na\\\"b`\"",
		},
		{
			name:       "backtick_closed_early_without_delim_does_not_trap",
			lines:      []string{"out=`cat <<EOF", "hello`"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=`cat <<EOF\nhello`",
		},
		{
			name:       "backtick_close_then_trailing_backslash_continuation",
			lines:      []string{"out=`cat <<EOF", "hello", "EOF` \\", "&& echo ok"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=`cat <<EOF\nhello\nEOF` \\\n&& echo ok",
		},
	}

	for _, tc := range interactiveCases {
		t.Run("interactive_"+tc.name, func(t *testing.T) {
			assertHeredocSequence(t, tc.lines, tc.wantPrompt, tc.wantBlock)
		})
	}

	// Verify pasted multiline backtick heredocs closed on the delimiter line also complete cleanly.
	for _, tc := range []struct {
		name  string
		lines []string
	}{
		{"paste_plain", []string{"out=`cat <<EOF", "hello", "EOF`"}},
		{"paste_dq", []string{`out="` + "`cat <<EOF", "hello", "EOF`\" && echo \"a << b\""}},
		{"paste_param_expand", []string{"echo \"${x:-`cat <<EOF", "hi", "EOF`}\""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertPasteCompletesOnFinalLine(t, tc.lines)
		})
	}
}

func TestMultilineBuffer_ParamExpandSubscriptQuotes(t *testing.T) {
	heredocCases := []struct {
		name       string
		lines      []string
		wantPrompt string
		wantBlock  string
	}{
		{
			name:       "dq_assoc_sq_with_double_quote_then_heredoc",
			lines:      []string{`echo "${arr['a"b']}" && cat <<EOF`, "hi", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo \"${arr['a\"b']}\" && cat <<EOF\nhi\nEOF",
		},
		{
			name:       "dq_assoc_sq_with_rbrace_and_quote_then_heredoc",
			lines:      []string{`echo "${arr['a}"b']}" && cat <<EOF`, "hi", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo \"${arr['a}\"b']}\" && cat <<EOF\nhi\nEOF",
		},
		{
			name:       "dq_assoc_sq_with_default_op_then_heredoc",
			lines:      []string{`echo "${arr['a}b']:-"x"}" && cat <<EOF`, "hi", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo \"${arr['a}b']:-\"x\"}\" && cat <<EOF\nhi\nEOF",
		},
		{
			name:       "dq_assoc_length_prefix_sq_then_heredoc",
			lines:      []string{`echo "${#arr['a"b']}" && cat <<EOF`, "hi", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo \"${#arr['a\"b']}\" && cat <<EOF\nhi\nEOF",
		},
		{
			name:       "dq_posix_apostrophe_after_operator_still_literal",
			lines:      []string{`echo "${foo:-'a}" && cat <<EOF`, "hi", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo \"${foo:-'a}\" && cat <<EOF\nhi\nEOF",
		},
		{
			name:       "dq_prefix_strip_bracket_apostrophe_still_literal",
			lines:      []string{`echo "${foo#['a}" && cat <<EOF`, "hi", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo \"${foo#['a}\" && cat <<EOF\nhi\nEOF",
		},
	}

	for _, tc := range heredocCases {
		t.Run(tc.name, func(t *testing.T) {
			assertHeredocSequence(t, tc.lines, tc.wantPrompt, tc.wantBlock)
		})
	}

	for _, line := range []string{
		`echo "${arr['a}$(cat <<EOF']}"`,
		`echo "${arr['a]b}$(cat <<EOF']}"`,
		`echo "${!arr['a}$(cat <<EOF']}"`,
	} {
		var buf execrepl.MultilineBuffer
		block, done := buf.FeedLine(line)
		if !done || block != line {
			t.Errorf("line %q falsely triggered continuation: block=%q done=%v prompt=%q", line, block, done, buf.ContinuationPrompt())
		}
	}
}

func TestMultilineBuffer_CmdSubstRedirKeywordsAndNestedCase(t *testing.T) {
	noTrigger := []string{
		// Prefix redirections to target named "case" inside $(...) must not start a case block.
		`out="$(<<<case cat && echo in)" && echo "a << b"`,
		`out="$(<case cat && echo in)" && echo "a << b"`,
		`out="$(>case echo in)" && echo "a << b"`,
		`out="$(>&case echo in)" && echo "a << b"`,
		`out="$(&>case echo in)" && echo "a << b"`,
		// time flags and coproc before case, plus spaceless bare arithmetic.
		`out="$(time -p case $x in a) echo "a << b" ;; esac)"`,
		`out="$(time -- case $x in a) echo "a << b" ;; esac)"`,
		`out="$(time -p -- case $x in a) echo "a << b" ;; esac)"`,
		`out="$(coproc case $x in a) echo "a << b" ;; esac; wait)"`,
		`out="$(coproc MY { case $x in a) echo "a << b" ;; esac; })"`,
		`time((1<<2))`,
		`coproc((1<<2))`,
		// Nested case inside subshell ending after compound commands without ';' before esac.
		`out="$(case $x in a) (case $y in b) (echo hi) esac) ;; c) echo "a << b" ;; esac)"`,
		`out="$(case $x in a) (case $y in b) { echo hi; } esac) ;; c) echo "a << b" ;; esac)"`,
		`out="$(case $x in a) (case $y in b) for i in 1; do echo $i; done esac) ;; c) echo "a << b" ;; esac)"`,
		`out="$(case $x in a) (case $y in b) if true; then echo 1; fi esac) ;; c) echo "a << b" ;; esac)"`,
		`out="$(case $x in a) true & esac)" && echo "a << b"`,
		// Speculative case in arithmetic must not pop on esac after && / || / |.
		`echo $(( (case + in) && esac + (1 << 2) ))`,
		`echo $(( (case + in) || esac + (1 << 2) ))`,
		`echo $(( (case + in) | esac + (1 << 2) ))`,
	}
	for _, line := range noTrigger {
		var buf execrepl.MultilineBuffer
		block, done := buf.FeedLine(line)
		if !done || block != line {
			t.Errorf("line %q falsely triggered continuation: block=%q done=%v prompt=%q", line, block, done, buf.ContinuationPrompt())
		}
	}

	heredocCases := []struct {
		name       string
		lines      []string
		wantPrompt string
		wantBlock  string
	}{
		{
			name:       "prefix_herestring_case_then_heredoc",
			lines:      []string{`out="$(<<<case cat && echo in)" && cat <<EOF`, "hi", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"$(<<<case cat && echo in)\" && cat <<EOF\nhi\nEOF",
		},
		{
			name:       "prefix_lt_case_then_heredoc",
			lines:      []string{`out="$(<case cat && echo in)" && cat <<EOF`, "hi", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"$(<case cat && echo in)\" && cat <<EOF\nhi\nEOF",
		},
		{
			name:       "time_p_case_heredoc",
			lines:      []string{`out="$(time -p case $x in a) cat <<EOF ;; esac)"`, "hi", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"$(time -p case $x in a) cat <<EOF ;; esac)\"\nhi\nEOF",
		},
		{
			name:       "coproc_case_heredoc",
			lines:      []string{`out="$(coproc case $x in a) cat <<EOF ;; esac)"`, "hi", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "out=\"$(coproc case $x in a) cat <<EOF ;; esac)\"\nhi\nEOF",
		},
	}
	for _, tc := range heredocCases {
		t.Run(tc.name, func(t *testing.T) {
			assertHeredocSequence(t, tc.lines, tc.wantPrompt, tc.wantBlock)
		})
	}
}

func TestMultilineBuffer_SplitArithCloseAndMultilineNestedSubshell(t *testing.T) {
	heredocCases := []struct {
		name       string
		lines      []string
		wantPrompt string
		wantBlock  string
	}{
		{
			name:       "arith_2line_split_close_paren",
			lines:      []string{`echo $(( 1 << 2 )\`, ") && cat <<EOF", "hi", "EOF"},
			wantPrompt: "... ",
			wantBlock:  "echo $(( 1 << 2 )\\\n) && cat <<EOF\nhi\nEOF",
		},
		{
			name:       "arith_3line_split_close_paren",
			lines:      []string{`echo $(( 1 << 2 \`, `)\`, ") && cat <<EOF", "hi", "EOF"},
			wantPrompt: "... ",
			wantBlock:  "echo $(( 1 << 2 \\\n)\\\n) && cat <<EOF\nhi\nEOF",
		},
		{
			name:       "arith_nested_parens_2line_split_close",
			lines:      []string{`echo $(( (1 << 2) )\`, ") && cat <<EOF", "hi", "EOF"},
			wantPrompt: "... ",
			wantBlock:  "echo $(( (1 << 2) )\\\n) && cat <<EOF\nhi\nEOF",
		},
		{
			name:       "arith_chained_bs_between_split_close_parens",
			lines:      []string{`echo $(( 1 << 2 )\`, `\`, ") && cat <<EOF", "hi", "EOF"},
			wantPrompt: "... ",
			wantBlock:  "echo $(( 1 << 2 )\\\n\\\n) && cat <<EOF\nhi\nEOF",
		},
		{
			name:       "bare_nested_subshell_bs_cont_heredoc",
			lines:      []string{`((cat <<EOF \`, "); echo ok)", "hi", "EOF"},
			wantPrompt: "... ",
			wantBlock:  "((cat <<EOF \\\n); echo ok)\nhi\nEOF",
		},
	}
	for _, tc := range heredocCases {
		t.Run(tc.name, func(t *testing.T) {
			assertHeredocSequence(t, tc.lines, tc.wantPrompt, tc.wantBlock)
		})
	}

	// Pasted multiline $((cat <<EOF ... ); echo ok) && cat <<EOF2 must unwind speculative frameArith
	// so both EOF and EOF2 are properly matched.
	assertPasteOpensAndClosesHeredoc(t,
		[]string{"out=$((cat <<EOF", "hi", "EOF", "); echo ok) && cat <<EOF2"},
		[]string{"world", "EOF2"},
		"heredoc(EOF2)> ",
	)

	// Adversarial deep speculative arithmetic rejections stay linear O(N).
	var buf execrepl.MultilineBuffer
	for range 20_000 {
		if _, done := buf.FeedPasteLine("((", true); done {
			t.Fatal("deferred paste must not complete early")
		}
	}
	for range 20_000 {
		if _, done := buf.FeedPasteLine(");", true); done {
			t.Fatal("deferred paste must not complete early")
		}
	}
	block, done := buf.FeedPasteLine("echo ok", false)
	if !done || !strings.HasSuffix(block, "\necho ok") || buf.Active() {
		t.Fatalf("deep speculative arith rejection got (len=%d, done=%v, active=%v)", len(block), done, buf.Active())
	}
}

func TestMultilineBuffer_DelimiterEdgeCasesAndFDs(t *testing.T) {
	heredocCases := []struct {
		name       string
		lines      []string
		wantPrompt string
		wantBlock  string
	}{
		{
			name:       "locale_dollar_double_quoted_delim",
			lines:      []string{`cat <<$"EOF"`, "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "cat <<$\"EOF\"\nhello\nEOF",
		},
		{
			name:       "locale_dollar_double_quoted_delim_bs_cont",
			lines:      []string{`cat <<$"EO\`, `F"`, "hello", "EOF"},
			wantPrompt: "... ",
			wantBlock:  "cat <<$\"EO\\\nF\"\nhello\nEOF",
		},
		{
			name:       "backtick_word_delim",
			lines:      []string{"cat <<`EOF`", "hello", "`EOF`"},
			wantPrompt: "heredoc(`EOF`)> ",
			wantBlock:  "cat <<`EOF`\nhello\n`EOF`",
		},
		{
			name:       "backtick_word_with_space_delim",
			lines:      []string{"cat <<`E F`", "hello", "`E F`"},
			wantPrompt: "heredoc(`E F`)> ",
			wantBlock:  "cat <<`E F`\nhello\n`E F`",
		},
		{
			name:       "word_with_backtick_suffix_delim",
			lines:      []string{"cat <<foo`bar`", "hello", "foo`bar`"},
			wantPrompt: "heredoc(foo`bar`)> ",
			wantBlock:  "cat <<foo`bar`\nhello\nfoo`bar`",
		},
		{
			name:       "cmdsubst_literal_delim",
			lines:      []string{"cat <<$(EOF)", "hello", "$(EOF)"},
			wantPrompt: "heredoc($(EOF))> ",
			wantBlock:  "cat <<$(EOF)\nhello\n$(EOF)",
		},
		{
			name:       "param_expand_space_literal_delim",
			lines:      []string{"cat <<${EOF }", "hello", "${EOF }"},
			wantPrompt: "heredoc(${EOF })> ",
			wantBlock:  "cat <<${EOF }\nhello\n${EOF }",
		},
		{
			name:       "ansic_trailing_backslash_c_before_quote",
			lines:      []string{`cat <<$'a\c'`, "hello", `a\c`},
			wantPrompt: `heredoc(a\c)> `,
			wantBlock:  "cat <<$'a\\c'\nhello\na\\c",
		},
		{
			name:       "ansic_ctrl_double_backslash_end",
			lines:      []string{`cat <<$'\c\\'`, "hello", "\x1c"},
			wantPrompt: "heredoc()> ",
			wantBlock:  "cat <<$'\\c\\\\'\nhello\n\x1c",
		},
		{
			name:       "ansic_ctrl_double_backslash_mid",
			lines:      []string{`cat <<$'a\c\\b'`, "hello", "a\x1cb"},
			wantPrompt: "heredoc(ab)> ",
			wantBlock:  "cat <<$'a\\c\\\\b'\nhello\na\x1cb",
		},
		{
			name:       "ansic_ctrl_escaped_single_quote",
			lines:      []string{`cat <<$'a\c\'b'`, "hello", "a\x1c'b"},
			wantPrompt: "heredoc(a'b)> ",
			wantBlock:  "cat <<$'a\\c\\'b'\nhello\na\x1c'b",
		},
		{
			name:       "named_fd_var_heredoc",
			lines:      []string{"exec {fd}<<EOF", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "exec {fd}<<EOF\nhello\nEOF",
		},
		{
			name:       "nonzero_fd_heredoc",
			lines:      []string{"cat 2<<EOF", "hello", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "cat 2<<EOF\nhello\nEOF",
		},
	}

	for _, tc := range heredocCases {
		t.Run(tc.name, func(t *testing.T) {
			assertHeredocSequence(t, tc.lines, tc.wantPrompt, tc.wantBlock)
		})
	}

	// Unclosed backtick/paired-syntax delimiters must not trap.
	for _, line := range []string{
		"cat <<`UNCLOSED",
		"cat <<$(UNCLOSED",
		"cat <<${UNCLOSED",
		`cat <<$"UNCLOSED`,
	} {
		var buf execrepl.MultilineBuffer
		block, done := buf.FeedLine(line)
		if !done || block != line {
			t.Errorf("line %q falsely triggered continuation: block=%q done=%v prompt=%q", line, block, done, buf.ContinuationPrompt())
		}
	}
}

func TestMultilineBuffer_NilReceiverSafe(t *testing.T) {
	var nilBuf *execrepl.MultilineBuffer
	if nilBuf.Active() {
		t.Fatal("nil buffer should not be active")
	}
	if nilBuf.ByteLen() != 0 {
		t.Fatalf("nil ByteLen = %d, want 0", nilBuf.ByteLen())
	}
	if got := nilBuf.ContinuationPrompt(); got != "" {
		t.Fatalf("nil ContinuationPrompt = %q, want empty", got)
	}
	if got := nilBuf.FormatContinuationPrompt(">> ", nil); got != "" {
		t.Fatalf("nil FormatContinuationPrompt = %q, want empty", got)
	}
	nilBuf.Reset()
}

func TestMultilineBuffer_ScopedHeredocDefersWhileQuoteOrSubstOpen(t *testing.T) {
	// 1. Paste stuck-incomplete regression: closing '"' on line 2 must not be swallowed
	// as heredoc body, otherwise stale frameDoubleQuote flips quote parity on line 5.
	assertPasteCompletesOnFinalLine(t, []string{
		`cat <<EOF && echo "hello`,
		`world"`,
		`body`,
		`EOF`,
		`echo "a << b"`,
	})

	// 2. Paste false-complete regression: line 5 `cat <<EOF2` must NOT be swallowed by a
	// stale frameDoubleQuote from line 1.
	assertPasteOpensAndClosesHeredoc(t,
		[]string{
			`cat <<EOF && echo "hello`,
			`world"`,
			`body`,
			`EOF`,
			`cat <<EOF2`,
		},
		[]string{"body2", "EOF2"},
		"heredoc(EOF2)> ",
	)

	// 3. Paste premature-close regression: `EOF` inside single quotes on line 2 must NOT
	// close the outer heredoc before the closing quote on line 3.
	assertPasteCompletesOnFinalLine(t, []string{
		`cat <<EOF && echo '`,
		`EOF`,
		`'`,
		`cat <<INNER`,
		`EOF`,
	})

	// 4. Nested outer heredoc + inner backtick heredoc: INNER must be consumed first
	// inside the backtick, then OUTER after the backtick closes (both interactive & paste).
	t.Run("nested_outer_and_backtick_inner_interactive", testNestedOuterAndBacktickInnerInteractive)

	t.Run("nested_outer_and_backtick_inner_paste", func(t *testing.T) {
		assertPasteCompletesOnFinalLine(t, []string{
			"cat <<OUTER && out=`cat <<INNER",
			"inner_body",
			"INNER`",
			"outer_body",
			"OUTER",
		})
	})

	// 5. Nested outer heredoc + inner $(...) heredoc (interactive & paste).
	t.Run("nested_outer_and_cmdsubst_inner_interactive", testNestedOuterAndCmdSubstInnerInteractive)

	t.Run("nested_outer_and_cmdsubst_inner_paste", func(t *testing.T) {
		assertPasteCompletesOnFinalLine(t, []string{
			"cat <<OUTER && out=$(cat <<INNER",
			"inner_body",
			"INNER",
			")",
			"outer_body",
			"OUTER",
		})
	})

	// 6. Backtick heredoc deferred while an inner quote inside the same backtick is open,
	// then closed early on the line closing both quote and backtick.
	assertPasteCompletesOnFinalLine(t, []string{
		"out=`cat <<EOF && echo \"hello",
		"world\"` && echo \"a << b\"",
	})

	// 7. Nested $(cat <<EOF) closed on line 1 inside an outer multiline $(...) bubbles
	// to the enclosing $(...), not top level.
	assertPasteCompletesOnFinalLine(t, []string{
		`out=$(echo "$(cat <<EOF)"`,
		`body`,
		`EOF`,
		`echo "a << b")`,
	})
}

func testNestedOuterAndBacktickInnerInteractive(t *testing.T) {
	var buf execrepl.MultilineBuffer
	if _, done := buf.FeedLine("cat <<OUTER && out=`cat <<INNER"); done {
		t.Fatal("expected pending inner & outer heredocs")
	}
	if got := buf.ContinuationPrompt(); got != "heredoc(INNER)> " {
		t.Fatalf("prompt after line 1 = %q, want heredoc(INNER)> ", got)
	}
	if _, done := buf.FeedLine("inner_body"); done {
		t.Fatal("still inside INNER")
	}
	if _, done := buf.FeedLine("INNER`"); done {
		t.Fatal("closing INNER backtick must still wait for OUTER")
	}
	if got := buf.ContinuationPrompt(); got != "heredoc(OUTER)> " {
		t.Fatalf("prompt after closing INNER = %q, want heredoc(OUTER)> ", got)
	}
	if _, done := buf.FeedLine("outer_body"); done {
		t.Fatal("still inside OUTER")
	}
	block, done := buf.FeedLine("OUTER")
	want := "cat <<OUTER && out=`cat <<INNER\ninner_body\nINNER`\nouter_body\nOUTER"
	if !done || block != want {
		t.Fatalf("got (%q, %v), want (%q, true)", block, done, want)
	}
}

func testNestedOuterAndCmdSubstInnerInteractive(t *testing.T) {
	var buf execrepl.MultilineBuffer
	if _, done := buf.FeedLine("cat <<OUTER && out=$(cat <<INNER"); done {
		t.Fatal("expected pending INNER & OUTER")
	}
	if got := buf.ContinuationPrompt(); got != "heredoc(INNER)> " {
		t.Fatalf("prompt after line 1 = %q, want heredoc(INNER)> ", got)
	}
	if _, done := buf.FeedLine("inner_body"); done {
		t.Fatal("still inside INNER")
	}
	if _, done := buf.FeedLine("INNER"); done {
		t.Fatal("must still wait for ')' and OUTER")
	}
	if got := buf.ContinuationPrompt(); got != "... " {
		t.Fatalf("prompt waiting for ')' = %q, want '... '", got)
	}
	if _, done := buf.FeedLine(")"); done {
		t.Fatal("after closing ')', must wait for OUTER")
	}
	if got := buf.ContinuationPrompt(); got != "heredoc(OUTER)> " {
		t.Fatalf("prompt after ')' = %q, want heredoc(OUTER)> ", got)
	}
	if _, done := buf.FeedLine("outer_body"); done {
		t.Fatal("still inside OUTER")
	}
	block, done := buf.FeedLine("OUTER")
	want := "cat <<OUTER && out=$(cat <<INNER\ninner_body\nINNER\n)\nouter_body\nOUTER"
	if !done || block != want {
		t.Fatalf("got (%q, %v), want (%q, true)", block, done, want)
	}
}

func TestMultilineBuffer_ClosedSingleLineBacktickDoesNotLeakHeredoc(t *testing.T) {
	// Per POSIX 2.6.3, a closed single-line backtick terminates its inner input stream at '`',
	// so inner <<EOF hits EOF immediately and must never trap waiting for outer lines.
	noTrigger := []string{
		"out=`cat <<EOF`",
		"out=\"`cat <<EOF`\"",
		"out=\"`cat <<\\\"EOF\\\"`\"",
		"echo ${foo:-`cat <<EOF`}",
		"out=`cat <<EOF` && echo ok",
	}
	for _, line := range noTrigger {
		var buf execrepl.MultilineBuffer
		block, done := buf.FeedLine(line)
		if !done || block != line || buf.Active() {
			t.Errorf("closed single-line backtick %q falsely waited for heredoc: block=%q done=%v prompt=%q",
				line, block, done, buf.ContinuationPrompt())
		}
	}

	// Closed single-line backtick with <<EOF followed by a real outer <<REAL must only wait for REAL.
	assertHeredocSequence(t,
		[]string{"out=`cat <<EOF` && cat <<REAL", "body", "REAL"},
		"heredoc(REAL)> ",
		"out=`cat <<EOF` && cat <<REAL\nbody\nREAL",
	)
	assertHeredocSequence(t,
		[]string{"out=\"`cat <<\\\"EOF\\\"`\" && cat <<REAL", "body", "REAL"},
		"heredoc(REAL)> ",
		"out=\"`cat <<\\\"EOF\\\"`\" && cat <<REAL\nbody\nREAL",
	)
}

func TestMultilineBuffer_BashArraySubscriptAssignmentsWithBitshift(t *testing.T) {
	noTrigger := []string{
		`arr[1<<2]=foo`,
		`arr[1 << 2]=baz`,
		`arr[1 << 2]+=bar`,
		`arr[a[1<<1]<<1]=baz`,
		`arr=( [1<<2]=hello )`,
		`arr=([1<<2]=hello [1 << 3]+=world)`,
		`arr+=( [1<<2]=b )`,
		`declare -a arr=( [1<<2]=hi )`,
		`declare -A m; m[a<<b]=ok`,
		`declare -A m; m["a]b"<<1]=x`,
		`declare -A m; m['a]b'<<1]=x`,
		`arr[$(echo 1)<<2]=c`,
		`out="$(arr[1<<2]=foo; echo ok)"`,
		`out="$(case $x in a) arr[1<<2]=foo ;; esac)"`,
	}
	for _, line := range noTrigger {
		var buf execrepl.MultilineBuffer
		block, done := buf.FeedLine(line)
		if !done || block != line || buf.Active() {
			t.Errorf("array subscript assignment %q falsely triggered heredoc: block=%q done=%v prompt=%q",
				line, block, done, buf.ContinuationPrompt())
		}
	}

	// Multiline compound array literal with [1<<2]=val elements.
	assertPasteCompletesOnFinalLine(t, []string{
		`arr=(`,
		`  [1<<2]=hello`,
		`  [1 << 3]+=world`,
		`)`,
	})

	// Real heredocs inside or after array subscript assignments must still be detected.
	heredocCases := []struct {
		name       string
		lines      []string
		wantPrompt string
		wantBlock  string
	}{
		{
			name:       "heredoc_after_array_assignment",
			lines:      []string{`arr[1<<2]=foo && cat <<EOF`, "body", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "arr[1<<2]=foo && cat <<EOF\nbody\nEOF",
		},
		{
			name:       "heredoc_in_rhs_cmdsubst_of_array_assignment",
			lines:      []string{`arr[1<<2]=$(cat <<EOF)`, "body", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "arr[1<<2]=$(cat <<EOF)\nbody\nEOF",
		},
		{
			name:       "heredoc_inside_array_subscript_cmdsubst",
			lines:      []string{`arr[$(cat <<EOF)]=foo`, "0", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "arr[$(cat <<EOF)]=foo\n0\nEOF",
		},
		{
			name:       "unclosed_bracket_word_does_not_suppress_heredoc",
			lines:      []string{`echo a[1 && cat <<EOF`, "body", "EOF"},
			wantPrompt: "heredoc(EOF)> ",
			wantBlock:  "echo a[1 && cat <<EOF\nbody\nEOF",
		},
	}
	for _, tc := range heredocCases {
		t.Run(tc.name, func(t *testing.T) {
			assertHeredocSequence(t, tc.lines, tc.wantPrompt, tc.wantBlock)
		})
	}

	// Pathological 100,000 unmatched `a[` must stay linear O(N).
	hugeBrackets := strings.Repeat("a[", 100_000)
	var buf execrepl.MultilineBuffer
	if block, done := buf.FeedLine(hugeBrackets); !done || len(block) != len(hugeBrackets) || buf.Active() {
		t.Fatalf("huge unmatched brackets got (len=%d, done=%v, active=%v)", len(block), done, buf.Active())
	}
}

func TestMultilineBuffer_EmptyLineAfterSplitArithClose(t *testing.T) {
	// Interactive: line 1 ends with `)\`, line 2 is empty -> unescaped newline separates `)`
	// from any later `)`, so speculative frameArith must be rejected and heredoc EOF opened.
	t.Run("interactive", func(t *testing.T) {
		var buf execrepl.MultilineBuffer
		if _, done := buf.FeedLine(`out=$(( cat <<EOF )\`); done {
			t.Fatal("expected line continuation on line 1")
		}
		if got := buf.ContinuationPrompt(); got != "... " {
			t.Fatalf("prompt after line 1 = %q, want '... '", got)
		}
		if _, done := buf.FeedLine(""); done {
			t.Fatal("empty line after )\\ must reject speculative arith and wait for EOF")
		}
		if got := buf.ContinuationPrompt(); got != "heredoc(EOF)> " {
			t.Fatalf("prompt after empty line = %q, want heredoc(EOF)> ", got)
		}
		if _, done := buf.FeedLine("hello"); done {
			t.Fatal("still inside EOF")
		}
		block, done := buf.FeedLine("EOF")
		want := "out=$(( cat <<EOF )\\\n\nhello\nEOF"
		if !done || block != want {
			t.Fatalf("got (%q, %v), want (%q, true)", block, done, want)
		}
	})

	// Paste: empty line after `)\` must clear pendingCloseParen so line 3 `)` cannot close
	// `))` across an unescaped newline.
	t.Run("paste_rejects_and_waits_for_heredoc", func(t *testing.T) {
		assertPasteOpensAndClosesHeredoc(t,
			[]string{`out=$(( cat <<EOF )\`, "", ")"},
			[]string{"hello", "EOF"},
			"heredoc(EOF)> ",
		)
	})

	t.Run("paste_full_valid_block", func(t *testing.T) {
		assertPasteCompletesOnFinalLine(t, []string{
			`out=$(( cat <<EOF )\`,
			"",
			"hello",
			"EOF",
			")",
		})
	})
}

func TestMultilineBuffer_ArithBitwiseAndWithEsac(t *testing.T) {
	noTrigger := []string{
		`case=1; in=2; esac=3; echo $(( (case + in) & esac + (1 << 2) ))`,
		`case=1; in=2; esac=3; echo $(( (case + in) + 1 & esac + (1 << 2) ))`,
		`case=1; in=2; esac=3; echo $(( (case + in) & esac << 2 ))`,
		`case=1; in=2; esac=3; echo $(( (case + in) & esac && (1 << 2) ))`,
		`case=1; in=2; esac=3; echo $(( (case + in) & esac || (1 << 2) ))`,
		`case=1; in=2; esac=3; echo $(( (case + in) & esac ))`,
		`echo $(( 1 << 2 )) && out="$(case $x in a) (case $y in b) true & esac) ;; c) echo hi ;; esac)" && echo $(( 3 << 4 ))`,
	}
	for _, line := range noTrigger {
		var buf execrepl.MultilineBuffer
		block, done := buf.FeedLine(line)
		if !done || block != line || buf.Active() {
			t.Errorf("line %q falsely triggered continuation: block=%q done=%v prompt=%q",
				line, block, done, buf.ContinuationPrompt())
		}
	}

	assertHeredocSequence(t,
		[]string{`case=1; in=2; esac=3; echo $(( (case + in) & esac + (1 << 2) )) && cat <<EOF`, "hi", "EOF"},
		"heredoc(EOF)> ",
		"case=1; in=2; esac=3; echo $(( (case + in) & esac + (1 << 2) )) && cat <<EOF\nhi\nEOF",
	)
}

func TestMultilineBuffer_PairedDelimiterWithQuotedClose(t *testing.T) {
	cases := []struct {
		name       string
		lines      []string
		wantPrompt string
		wantBlock  string
	}{
		{
			name:       "cmdsubst_delim_double_quoted_rparen",
			lines:      []string{`cat <<$(echo "a)b")`, "hi", `$(echo "a)b")`},
			wantPrompt: `heredoc($(echo "a)b"))> `,
			wantBlock:  "cat <<$(echo \"a)b\")\nhi\n$(echo \"a)b\")",
		},
		{
			name:       "cmdsubst_delim_single_quoted_rparen",
			lines:      []string{`cat <<$(echo 'a)b')`, "hi", `$(echo 'a)b')`},
			wantPrompt: `heredoc($(echo 'a)b'))> `,
			wantBlock:  "cat <<$(echo 'a)b')\nhi\n$(echo 'a)b')",
		},
		{
			name:       "cmdsubst_delim_ansic_quoted_rparen",
			lines:      []string{`cat <<$(echo $'a\')b')`, "hi", `$(echo $'a\')b')`},
			wantPrompt: `heredoc($(echo $'a\')b'))> `,
			wantBlock:  "cat <<$(echo $'a\\')b')\nhi\n$(echo $'a\\')b')",
		},
		{
			name:       "cmdsubst_delim_double_quoted_escaped_quote_and_backslash",
			lines:      []string{`cat <<$(echo "a\"b)c\\")`, "hi", `$(echo "a\"b)c\\")`},
			wantPrompt: `heredoc($(echo "a\"b)c\\"))> `,
			wantBlock:  "cat <<$(echo \"a\\\"b)c\\\\\")\nhi\n$(echo \"a\\\"b)c\\\\\")",
		},
		{
			name:       "param_expand_delim_double_quoted_rbrace",
			lines:      []string{`cat <<${x:-"a}b"}`, "hi", `${x:-"a}b"}`},
			wantPrompt: `heredoc(${x:-"a}b"})> `,
			wantBlock:  "cat <<${x:-\"a}b\"}\nhi\n${x:-\"a}b\"}",
		},
		{
			name:       "param_expand_delim_single_quoted_rbrace",
			lines:      []string{`cat <<${x:-'a}b'}`, "hi", `${x:-'a}b'}`},
			wantPrompt: `heredoc(${x:-'a}b'})> `,
			wantBlock:  "cat <<${x:-'a}b'}\nhi\n${x:-'a}b'}",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertHeredocSequence(t, tc.lines, tc.wantPrompt, tc.wantBlock)
		})
	}

	// Unclosed quote inside paired delimiter must not trap.
	for _, line := range []string{
		`cat <<$(echo "a)b`,
		`cat <<${x:-"a}b`,
	} {
		var buf execrepl.MultilineBuffer
		block, done := buf.FeedLine(line)
		if !done || block != line || buf.Active() {
			t.Errorf("unclosed paired delim %q falsely trapped: block=%q done=%v prompt=%q",
				line, block, done, buf.ContinuationPrompt())
		}
	}
}
