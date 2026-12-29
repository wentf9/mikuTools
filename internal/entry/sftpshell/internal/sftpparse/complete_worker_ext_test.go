package sftpparse_test

import (
	"context"
	"slices"
	"testing"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/internal/entry/internal/complete"
	"github.com/wentf9/xops-cli/internal/entry/sftpshell/internal/sftpparse"
	"github.com/wentf9/xops-cli/internal/i18n"
)

func TestCompleter_WindowsBackslashSymmetryAndNewDomains(t *testing.T) {
	defer goleak.VerifyNone(t)

	var seenLocalDirs []string
	var seenRemoteDirs []string
	c := complete.New(complete.Config{
		Commands: []string{"put", "get", "lll", "lshell", "ls"},
		ListLocal: func(_ context.Context, dir string) ([]complete.Entry, error) {
			seenLocalDirs = append(seenLocalDirs, dir)
			return mockLocalEntriesForDir(dir), nil
		},
		ListRemote: func(_ context.Context, dir string) ([]complete.Entry, error) {
			seenRemoteDirs = append(seenRemoteDirs, dir)
			if dir == "/tmp" {
				return []complete.Entry{{Name: "remote.txt"}}, nil
			}
			return []complete.Entry{{Name: "foo*bar.txt"}}, nil
		},
	})
	ctx := context.Background()

	assertWindowsPathCompletionCases(t, ctx, c)
	assertEscapeRoundTripAndNewDomains(t, ctx, c, seenLocalDirs, seenRemoteDirs)
}

func mockLocalEntriesForDir(dir string) []complete.Entry {
	switch dir {
	case "C:/Users":
		return []complete.Entry{{Name: "foo.txt"}}
	case "C:/":
		return []complete.Entry{{Name: "Users", IsDir: true}}
	case "C:/Program Files":
		return []complete.Entry{{Name: "app.exe"}}
	default:
		return []complete.Entry{{Name: "local.log"}}
	}
}

func assertWindowsPathCompletionCases(t *testing.T, ctx context.Context, c *complete.Completer) {
	t.Helper()
	r1 := c.Complete(ctx, []rune(`put C:\Users\f`), len(`put C:\Users\f`))
	if !r1.SingleExact || r1.Replacement != "C:/Users/foo.txt" || !r1.AppendSpace {
		t.Fatalf("Windows 无引号路径补全异常: %+v", r1)
	}
	r2 := c.Complete(ctx, []rune(`lll C:\`), len(`lll C:\`))
	if !r2.SingleExact || r2.Replacement != "C:/Users/" || r2.AppendSpace {
		t.Fatalf("lll Windows 盘符根补全异常: %+v", r2)
	}
	line := `put "C:\Program Files\" /tmp/r`
	r3 := c.Complete(ctx, []rune(line), len(line))
	if !r3.SingleExact || r3.Replacement != "/tmp/remote.txt" {
		t.Fatalf("双引号尾部反斜杠后第二参数补全异常: %+v", r3)
	}
	lineQ := `put "C:\Program Files\a`
	r4 := c.Complete(ctx, []rune(lineQ), len(lineQ))
	if !r4.SingleExact || r4.Replacement != `"C:/Program Files/app.exe"` {
		t.Fatalf("双引号 Windows 路径补全异常: %+v", r4)
	}
	rGlob := c.Complete(ctx, []rune(`ls foo\*b`), len(`ls foo\*b`))
	if !rGlob.SingleExact || rGlob.Replacement != `foo\*bar.txt` {
		t.Fatalf("Glob 元字符转义补全异常: %+v", rGlob)
	}
}

func assertEscapeRoundTripAndNewDomains(
	t *testing.T,
	ctx context.Context,
	c *complete.Completer,
	seenLocalDirs, seenRemoteDirs []string,
) {
	t.Helper()
	errSyntax := i18n.Sentinel(i18n.KeySFTPSyntax)
	samples := []string{
		`C:\Users\foo`,
		`C:\`,
		`foo bar`,
		`foo*bar?baz[1]`,
		`#hash`,
		`a'b"c`,
		`\\server\share`,
	}
	for _, sample := range samples {
		esc := complete.EscapeUnquoted(sample)
		toks, err := sftpparse.ParseLine(esc, errSyntax)
		if err != nil || !slices.Equal(toks, []string{sample}) {
			t.Fatalf("EscapeUnquoted/ParseLine 往返不对称: sample=%q esc=%q toks=%#v err=%v", sample, esc, toks, err)
		}
	}
	if rLshell := c.Complete(ctx, []rune("lshell a"), len("lshell a")); len(rLshell.Candidates) != 0 {
		t.Fatalf("lshell 不应返回路径候选: %+v", rLshell)
	}
	if !slices.Contains(seenLocalDirs, "C:/") || !slices.Contains(seenRemoteDirs, "/tmp") {
		t.Fatalf("目录列举域分布异常: local=%v remote=%v", seenLocalDirs, seenRemoteDirs)
	}
}
