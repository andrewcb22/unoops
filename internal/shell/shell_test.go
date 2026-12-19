package shell

import "testing"

func TestReadOnly(t *testing.T) {
	for line, want := range map[string]bool{
		"": true, "ls -la": true, "git status": true, "cd ..": true, "Get-ChildItem": true,
		"rm -rf x": false, "ls > out": false, "cat a | tee b": false, "echo $(rm x)": false,
		"git reset --hard": false, "git": false, "ls; rm x": false, "ls && rm x": false,
		"X=1 ls": false, "git log --output=f": false, "find . -delete": false, "sort -o a a": false,
	} {
		if got := ReadOnly(line); got != want {
			t.Errorf("ReadOnly(%q) = %v", line, got)
		}
	}
}
