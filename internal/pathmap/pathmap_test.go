package pathmap

import "testing"

func TestRewritePrefixWindowsPaths(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  string
	}{
		{name: "root", value: `C:\example\old`, want: `E:\work\new`},
		{name: "child", value: `C:\example\old\pkg`, want: `E:\work\new\pkg`},
		{name: "slashes", value: `C:/example/old/pkg`, want: `E:/work/new/pkg`},
		{name: "extended", value: `\\?\C:\example\old`, want: `\\?\E:\work\new`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, changed := RewritePrefix(tt.value, `C:\example\old`, `E:\work\new`)
			if !changed || got != tt.want {
				t.Fatalf("RewritePrefix() = %q, %v; want %q, true", got, changed, tt.want)
			}
		})
	}
}

func TestRewritePrefixRejectsSibling(t *testing.T) {
	got, changed := RewritePrefix(`C:\example\old-copy`, `C:\example\old`, `E:\new`)
	if changed || got != `C:\example\old-copy` {
		t.Fatalf("sibling path changed: %q, %v", got, changed)
	}
}

func TestEncodeClaudeBucket(t *testing.T) {
	got := EncodeClaudeBucket(`C:\src\old-project`)
	if got != "C--src-old-project" {
		t.Fatalf("unexpected Claude bucket: %q", got)
	}
}

func TestEncodeKimiWorkspaceMatchesOfficialAlgorithm(t *testing.T) {
	got := EncodeKimiWorkspace(`C:\example\My Project`)
	if got[:14] != "wd_my-project_" || len(got) != len("wd_my-project_")+12 {
		t.Fatalf("unexpected Kimi workspace id: %q", got)
	}
}

func TestEncodeKimiLegacyWorkspace(t *testing.T) {
	got := EncodeKimiLegacyWorkspace(`C:\example\My Project`)
	if got != "b1d7d68aacab0d2a6ff4c17b483f6fc8" {
		t.Fatalf("unexpected legacy Kimi workspace id: %q", got)
	}
}

func TestRewriteTextPreservesPathRepresentation(t *testing.T) {
	source := `C:\work\old`
	target := `E:\work\new`
	input := []byte("plain=C:\\work\\old\\pkg\njson=\\\"C:\\\\work\\\\old\\\"\nslash=C:/work/old/pkg")
	output, count := RewriteText(input, source, target)
	if count != 3 {
		t.Fatalf("count=%d output=%s", count, output)
	}
	want := "plain=E:\\work\\new\\pkg\njson=\\\"E:\\\\work\\\\new\\\"\nslash=E:/work/new/pkg"
	if string(output) != want {
		t.Fatalf("output=%q, want %q", output, want)
	}
}

func TestRewriteTextIsCaseInsensitiveAndRejectsSiblingPaths(t *testing.T) {
	source := `C:\work\old`
	target := `E:\work\new`
	input := []byte("sibling=C:\\work\\old-copy\n" +
		"lower=c:\\WORK\\OLD\\pkg\n" +
		"exact=C:\\work\\old\n")
	output, count := RewriteText(input, source, target)
	want := "sibling=C:\\work\\old-copy\n" +
		"lower=E:\\work\\new\\pkg\n" +
		"exact=E:\\work\\new\n"
	if count != 2 || string(output) != want {
		t.Fatalf("RewriteText() count=%d output=%q, want count=2 output=%q", count, output, want)
	}
}

func TestRewriteTextDoesNotRewriteTargetAgain(t *testing.T) {
	source := `C:\work\old`
	target := `C:\work\old-new`
	input := []byte(`path=C:\work\old\file`)
	output, count := RewriteText(input, source, target)
	want := `path=C:\work\old-new\file`
	if count != 1 || string(output) != want {
		t.Fatalf("RewriteText() count=%d output=%q, want count=1 output=%q", count, output, want)
	}
}
