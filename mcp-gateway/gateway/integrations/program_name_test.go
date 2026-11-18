package integrations

import "testing"

func TestProgramStemAndFileAgreeOnEverySystem(t *testing.T) {
	for _, c := range []struct{ goos, file, stem, program string }{
		{"windows", "oa-claude-integration.EXE", "oa-claude-integration", "oa-claude-integration.exe"},
		{"windows", "oa-claude-integration", "oa-claude-integration", "oa-claude-integration.exe"},
		{"linux", "oa-claude-integration.exe", "oa-claude-integration.exe", "oa-claude-integration.exe"},
		{"darwin", "oa-claude-integration", "oa-claude-integration", "oa-claude-integration"},
	} {
		if got := programStem(c.goos, c.file); got != c.stem {
			t.Errorf("programStem(%s, %s) = %s, want %s", c.goos, c.file, got, c.stem)
		}
		if got := programFile(c.goos, c.stem); got != c.program {
			t.Errorf("programFile(%s, %s) = %s, want %s", c.goos, c.stem, got, c.program)
		}
	}
}
