package execrepl_test

import (
	"strings"
	"testing"

	"github.com/wentf9/xops-cli/internal/entry/execrepl"
)

func TestBuildEditTemplate_EmptyStartsWithBlankLineForShebang(t *testing.T) {
	tmpl := execrepl.BuildEditTemplate("", []string{
		"Write your script above the scissors line.",
		"# Already commented",
		"",
		"Multi\nLine",
	})
	lines := strings.Split(tmpl, "\n")
	if len(lines) < 6 {
		t.Fatalf("unexpected template lines: %#v", lines)
	}
	if lines[0] != "" {
		t.Fatalf("line 1 must be blank for shebang, got %q", lines[0])
	}
	if lines[1] != execrepl.ScissorsLine {
		t.Fatalf("line 2 = %q, want ScissorsLine", lines[1])
	}
	if lines[2] != "# Write your script above the scissors line." {
		t.Fatalf("line 3 = %q", lines[2])
	}
	if lines[3] != "# Already commented" {
		t.Fatalf("line 4 = %q", lines[3])
	}
	if lines[4] != "#" {
		t.Fatalf("line 5 = %q, want '#'", lines[4])
	}
	if lines[5] != "# Multi" || lines[6] != "# Line" {
		t.Fatalf("multi-line comment split mismatch: %q, %q", lines[5], lines[6])
	}

	// Saving untouched empty template signals cancel.
	if script, ok := execrepl.ExtractEditedScript(tmpl); ok || script != "" {
		t.Fatalf("untouched empty template got (%q, %v), want (\"\", false)", script, ok)
	}
}

func TestBuildEditTemplate_WithInitialDraftRoundtrip(t *testing.T) {
	draft := "#!/usr/bin/env bash\n# deploy step\necho ok\n"
	tmpl := execrepl.BuildEditTemplate(draft, []string{"Guidance line"})
	if !strings.HasPrefix(tmpl, draft+execrepl.ScissorsLine+"\n# Guidance line\n") {
		t.Fatalf("unexpected template:\n%s", tmpl)
	}
	got, ok := execrepl.ExtractEditedScript(tmpl)
	if !ok || got != draft {
		t.Fatalf("ExtractEditedScript roundtrip got (%q, %v), want (%q, true)", got, ok, draft)
	}

	// Draft without trailing newline gets normalized newline before scissors.
	tmplNoNL := execrepl.BuildEditTemplate("echo hi", []string{"Hint"})
	gotNoNL, ok := execrepl.ExtractEditedScript(tmplNoNL)
	if !ok || gotNoNL != "echo hi\n" {
		t.Fatalf("draft without trailing LF got (%q, %v), want (%q, true)", gotNoNL, ok, "echo hi\n")
	}
}

func TestExtractEditedScript_EdgeCases(t *testing.T) {
	cases := []struct {
		name   string
		raw    string
		want   string
		wantOK bool
	}{
		{
			name:   "crlf_and_comments_preserved",
			raw:    "#!/usr/bin/env bash\r\n# user comment\r\necho hi\r\n" + execrepl.ScissorsLine + "\r\n# ignored\r\n",
			want:   "#!/usr/bin/env bash\n# user comment\necho hi\n",
			wantOK: true,
		},
		{
			name:   "scissors_trailing_spaces_matched",
			raw:    "echo ok\n" + execrepl.ScissorsLine + "   \n# ignored\n",
			want:   "echo ok\n",
			wantOK: true,
		},
		{
			name:   "whitespace_only_above_scissors_cancels",
			raw:    "   \n\t\r\n" + execrepl.ScissorsLine + "\n# guidance\n",
			want:   "",
			wantOK: false,
		},
		{
			name:   "starts_with_scissors_cancels",
			raw:    execrepl.ScissorsLine + "\n# guidance\n",
			want:   "",
			wantOK: false,
		},
		{
			name:   "no_scissors_keeps_all",
			raw:    "echo one\r\necho two\r\n",
			want:   "echo one\necho two\n",
			wantOK: true,
		},
		{
			name:   "empty_input_cancels",
			raw:    "  \r\n\t ",
			want:   "",
			wantOK: false,
		},
		{
			name:   "embedded_scissors_inside_command_not_cut",
			raw:    "echo \"" + execrepl.ScissorsLine + "\"\n" + execrepl.ScissorsLine + "\n# drop\n",
			want:   "echo \"" + execrepl.ScissorsLine + "\"\n",
			wantOK: true,
		},
		{
			name:   "utf8_bom_untouched_template_cancels",
			raw:    "\xef\xbb\xbf\n" + execrepl.ScissorsLine + "\n# guidance\n",
			want:   "",
			wantOK: false,
		},
		{
			name:   "utf8_bom_prefix_on_scissors_line_cancels",
			raw:    "\xef\xbb\xbf" + execrepl.ScissorsLine + "\n# guidance\n",
			want:   "",
			wantOK: false,
		},
		{
			name:   "utf8_bom_stripped_preserving_shebang",
			raw:    "\xef\xbb\xbf#!/usr/bin/env bash\r\necho ok\r\n" + execrepl.ScissorsLine + "\r\n# hint\r\n",
			want:   "#!/usr/bin/env bash\necho ok\n",
			wantOK: true,
		},
		{
			name:   "utf8_bom_whitespace_only_cancels",
			raw:    "\xef\xbb\xbf   \r\n\t ",
			want:   "",
			wantOK: false,
		},
		{
			name:   "bare_cr_line_endings_and_scissors_stripped",
			raw:    "echo one\recho two\r" + execrepl.ScissorsLine + "\r# ignored\r",
			want:   "echo one\necho two\n",
			wantOK: true,
		},
		{
			name:   "comment_only_above_scissors_preserved",
			raw:    "# just a user comment\n" + execrepl.ScissorsLine + "\n# guidance\n",
			want:   "# just a user comment\n",
			wantOK: true,
		},
		{
			name:   "scissors_trailing_bare_cr_at_eof",
			raw:    "echo ok\n" + execrepl.ScissorsLine + "\r",
			want:   "echo ok\n",
			wantOK: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := execrepl.ExtractEditedScript(tc.raw)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("ExtractEditedScript got (%q, %v), want (%q, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestBuildEditTemplate_NormalizesBareCR(t *testing.T) {
	tmpl := execrepl.BuildEditTemplate("echo one\recho two", []string{"Hint1\rHint2"})
	if strings.Contains(tmpl, "\r") {
		t.Fatalf("BuildEditTemplate must normalize bare CR, got %q", tmpl)
	}
	wantPrefix := "echo one\necho two\n" + execrepl.ScissorsLine + "\n# Hint1\n# Hint2\n"
	if tmpl != wantPrefix {
		t.Fatalf("BuildEditTemplate = %q, want %q", tmpl, wantPrefix)
	}
	got, ok := execrepl.ExtractEditedScript(tmpl)
	if !ok || got != "echo one\necho two\n" {
		t.Fatalf("roundtrip got (%q, %v), want (%q, true)", got, ok, "echo one\necho two\n")
	}
}
