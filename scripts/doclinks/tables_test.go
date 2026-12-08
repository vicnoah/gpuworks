package main

import (
	"strings"
	"testing"
)

// A row with more or fewer cells than its table's header is reported with
// its line: an unescaped pipe in a cell, even inside a code span, splits the
// cell and shifts the rest of the row. Code blocks hold no tables.
func TestTableProblems(t *testing.T) {
	page := strings.Join([]string{
		"| 方法 | 路径 |",
		"|---|---|",
		"| GET | `/a?x=1\\|2` 与 a \\| b |",
		"| GET | `/b?mode=<test|formal>` |",
		"",
		"```",
		"| not | a | table |",
		"```",
		"| x | y | z |",
		"| 1 | 2 | 3 |",
		"| 1 | 2 |",
		"",
		"~~~",
		"| a | b | c | d |",
		"| a | b |",
		"~~~",
		"````",
		"```",
		"| inside | a | longer | fence |",
		"| x | y |",
		"```",
		"````",
		"| p | q |",
		"| 1 | 2 | 3 |",
	}, "\n")
	got := strings.Join(tableProblems("p.md", page), "\n")
	want := strings.Join([]string{
		"p.md:4: table row has 3 cells, its header has 2 (escape a pipe inside a cell as \\|)",
		"p.md:11: table row has 2 cells, its header has 3 (escape a pipe inside a cell as \\|)",
		"p.md:24: table row has 3 cells, its header has 2 (escape a pipe inside a cell as \\|)",
	}, "\n")
	if got != want {
		t.Fatalf("problems =\n%s\nwant\n%s", got, want)
	}
}

// check reports split table rows in every page it reads.
func TestCheckReportsASplitTableRow(t *testing.T) {
	root := t.TempDir()
	write(t, root, "docs/reference/api.md", "# API\n\n| 方法 | 路径 | 说明 |\n|---|---|---|\n| GET | `/x?mode=a|b` | 取 x |\n")
	write(t, root, "docs-en/reference/api.md", "# API\n\n| Method | Path | What |\n|---|---|---|\n| GET | `/x?mode=a\\|b` | get x |\n")
	got, err := check(root)
	if err != nil {
		t.Fatal(err)
	}
	want := "docs/reference/api.md:5: table row has 4 cells, its header has 3 (escape a pipe inside a cell as \\|)"
	if strings.Join(got, "\n") != want {
		t.Fatalf("problems =\n%s\nwant\n%s", strings.Join(got, "\n"), want)
	}
}
